package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var errAttestedSessionConflict = errors.New("session_id is already owned by a runtime")
var errOriginTokenRevoked = errors.New("origin_token was revoked during attestation")

// runtimeRegistry is the node's registry of connected runtimes.
type runtimeRegistry struct {
	mu       sync.Mutex
	roModeMu sync.Mutex // serializes read-only bind cleanup against delayed mode commits; order: roModeMu -> mu/b.mu
	serial   int
	conns    map[int]*runtimeConn
	// Only a node-directed start can bind protected command input to a session.
	inputBindings map[string]*runtimeInputBinding
	// owner: session id -> the runtime listing it (the newest connection wins when two list the same id).
	owner     map[string]*runtimeConn
	processes nodekit.SessionProcesses // where each listed session runs, recorded before the list is seen
	underWay  nodekit.StartsUnderWay
	// watches is the serving hub connection's book of watched sessions, replaced under mu (renewWatches). A Node goes
	// through hubWatches, which does not hand it the book of the connection that replaced its own.
	watches atomic.Pointer[runtimereg.Watches]
	// known: session id -> the runtime that listed it or said it has it, kept after it leaves the list. A runtime
	// lists only its recent sessions (DSH: the latest 80 of thousands), but an older one is still its own: calls
	// about it go to that runtime, never to the terminal host as a Claude session to resume (that sent a DSH
	// session's message to herdr, on a machine without herdr).
	known map[string]knownSession
	// remoteSessions latches session IDs ever associated with a remote assistant runtime (caps.assistant &&
	// caps.remote_agent) so disconnects or ownership changes never drop the confirm-writes posture.
	remoteSessions map[string]struct{}
	// unclaimed: ids no connected runtime had when asked, until when not to ask again, and what the runtime whose own
	// id it is answered then (runtimeFor).
	unclaimed map[string]unclaimedID
	// unlisted: runtime id -> the Claude transcripts it names as sessions of its own that it does not list, kept a
	// while after it left (runtimeunlisted.go).
	unlisted map[string]runtimereg.Unlisted
	// away: runtime id -> the rows of its last list whose conversation is a Claude transcript here, listed as not
	// running for a while after it left (runtimeaway.go).
	away map[string]runtimereg.Away
	// forkLines caches each Claude transcript's fork lineage by path (runtimeunlisted.go).
	forkLines *runtimereg.ForkLineCache
	// rejoins: when the runtime socket opened and when each built-in companion the node relaunches last left, to tell
	// a runtime that is coming back from one that is away (runtimeextras.Rejoins). Set when made, then only read.
	rejoins *runtimeextras.Rejoins
	// codexClaims: runtime id -> the Codex app-server instances it serves itself, which the node does not attach to,
	// kept for codexclaims.Keep after it left (codex_instance_claims.go).
	codexClaims map[string]codexClaimsOf
	cards       *resident.CardTimes // when each card that waits was first asked for, over a restart of the node too
	// logf reports what an operator should fix (a launcher two runtimes offer); nil: nowhere. warned: said once each.
	logf   func(format string, args ...any)
	warned map[string]bool
	// hostOff says a runtime is an engine host the serving node does not enable (Node.engineHostOff, set by attach):
	// its launchers are neither listed nor started. nil: every runtime may offer launchers.
	hostOff func(runtime string) bool
	// started: sessions the hub started through a runtime (session.start), by session id: the runtime that started
	// it and when. Another runtime that comes to run one (pi's companion starts sessions in pi-web) is told the hub
	// drove it (runtime.driven), so its cards go to the phone first as the starter's would.
	started     map[string]startedSession
	compactions map[string]*runtimeCompaction
	// agyWork: per-conversation Antigravity companion driving state, so the non-Linux presence fallback distinguishes
	// the companion's own turns and settling transcript exports from an external terminal agy (#14561).
	agyWork map[string]*agy.WorkTurn
	// lastInstance: runtime id -> most recent non-empty hello.Instance, used to distinguish same-instance reconnects
	// (whose persistent Assistant workers stay alive) from restarts/preemptions by a different instance.
	lastInstance map[string]string
	// lastDataDir: runtime id -> most recent cleaned non-empty DataDir, used to detect profile switches across reconnects.
	lastDataDir map[string]string
	// originStarts holds single-use pending origin attestation tokens registered by sendRuntimeInput before
	// invoking session.start or session.send on a verified built-in companion.
	originStarts map[string]*runtimereg.PendingToken[*runtimeConn]
	// originEpoch tracks per-session monotonic revocation epochs so an in-flight attestSessionOrigin that
	// consumed a token before a concurrent demotion/close/interrupt cannot bind attestedPIDs after revocation.
	originEpoch     map[string]uint64
	originRevokeSeq uint64
	// originNow, originStartTTL, and originQueuedTTL are optionally set in unit tests for deterministic TTL checks.
	originNow       func() time.Time
	originStartTTL  time.Duration
	originQueuedTTL time.Duration
	// guestStarts holds single-use pending guest isolation attestation tokens registered before starting or sending
	// a guest/meeting.room conversation on a verified guest-isolated runtime (#20011).
	guestStarts map[string]*runtimereg.PendingToken[*runtimeConn]
	// How long a handed-over message and the removal of a workspace wait: zero is runtimeHandoverWait and
	// runtimeRemoveDeadline (tests doctor.Shorten them).
	handoverWait, removeWait time.Duration
	// closedWorkers retains still-alive worker OS PIDs across soft clears (omission, hub detach, companion
	// reconnect) and hard revocations (clearAttestedWorker, clearAttestedWorkerPID, demoteAttestedWorker, bind
	// overwrite) so a closing/revoked worker cannot impersonate Owner Assistant or bypass guestCaller while its
	// OS process is still alive. Keyed by worker PID; guarded by b.mu.
	closedWorkers map[int]closedAssistantWorker
	// initialListGen increments on every runtime's first runtime.sessions delivery; guarded by b.mu.
	initialListGen       uint64
	lastFirstListed      string
	desktopMembershipRev uint64
	roStarts             *runtimebind.Windows // read-only starts under way and what the failed ones left; guarded by b.mu
}

const (
	// maxPendingOriginStarts caps concurrent unconsumed originStarts entries to bound memory and lock scans.
	maxPendingOriginStarts = 256
)

type runtimeListSnapshot struct {
	unlistedName   string
	hasUnlisted    bool
	initialListGen uint64
	recorded       bool
}

// startedSession is who started a session for the hub, and when (runtimeRegistry.started).
type startedSession struct {
	runtime string
	at      time.Time
}

// drivenFor is how long after its start a session counts as driven from the hub (the runtime SDK's PHONE_DRIVEN_FOR).
const drivenFor = 6 * time.Hour

// maxStarted bounds runtimeRegistry.started; the oldest go first.
const maxStarted = 256

// noteStarted records that h started session id for the hub. Callers hold b.mu.
func (b *runtimeRegistry) noteStarted(h *runtimeConn, id string, now time.Time) {
	if b.started == nil {
		b.started = map[string]startedSession{}
	}
	b.started[id] = startedSession{runtime: h.hello.Runtime, at: now}
	for len(b.started) > maxStarted {
		oldest, at := "", now
		for k, v := range b.started {
			if !v.at.After(at) {
				oldest, at = k, v.at
			}
		}
		delete(b.started, oldest)
	}
}

// knownSession is the runtime a session belongs to, by the runtime's id (a reconnect is the same runtime).
type knownSession struct {
	runtime, label string
	remoteAgent    bool
	connSerial     int
	profileGen     uint64
	at             time.Time
}

// unclaimedID is an id no connected runtime had (runtimeRegistry.unclaimed): until when it is not asked about again,
// and the not-found of the runtime whose own id it is, when that one said so (nil otherwise).
type unclaimedID struct {
	until time.Time
	gone  error
}

// maxKnown bounds the remembered sessions; the oldest go first.
const maxKnown = 8192

func newRuntimeRegistry() *runtimeRegistry {
	b := &runtimeRegistry{conns: map[int]*runtimeConn{}, owner: map[string]*runtimeConn{}, known: map[string]knownSession{}, remoteSessions: map[string]struct{}{}, unclaimed: map[string]unclaimedID{}, warned: map[string]bool{}, lastInstance: map[string]string{}, lastDataDir: map[string]string{}, originStarts: map[string]*runtimereg.PendingToken[*runtimeConn]{}, guestStarts: map[string]*runtimereg.PendingToken[*runtimeConn]{}, rejoins: runtimeextras.NewRejoins(time.Now()), cards: resident.NewCardTimes(""), forkLines: runtimereg.NewForkLineCache(4000), roStarts: runtimebind.New(splitRuntimeChild)}
	b.renewWatches()
	return b
}

func (b *runtimeRegistry) forkLineCache() *runtimereg.ForkLineCache {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.forkLines == nil {
		b.forkLines = runtimereg.NewForkLineCache(4000)
	}
	return b.forkLines
}

// setHostOff replaces how launcher ownership excludes engine runtimes the serving node does not enable.
func (b *runtimeRegistry) setHostOff(off func(runtime string) bool) {
	b.mu.Lock()
	b.hostOff = off
	b.mu.Unlock()
}

// warnOnce logs a message once per key. Callers hold b.mu.
func (b *runtimeRegistry) warnOnce(key, format string, args ...any) {
	if b.logf == nil || b.warned[key] {
		return
	}
	b.warned[key] = true
	b.logf(format, args...)
}

// withShell merges runtime launchers with the login shell's, replacing only discovered CLI fallbacks. An explicit
// shell definition keeps its name (runtimeStart), so the form lists it once. Where the start's host is an
// engine runtime that runs only its own launchers, its list is its own and it runs its provider of the name
// (engineHostLaunchers, runtimeOfIn; runtimes_samekind.go). Logged once per name.
func (b *runtimeRegistry) withShell(runtime, shell []proto.Launcher) []proto.Launcher {
	out := runtimereg.MergeShellLaunchers(runtime, shell)
	// MergeShellLaunchers kept the shell slice's backing array semantics; the
	// warning path below needs the same name index, so rebuild it.
	var agyRuntime *proto.Launcher
	for _, launcher := range runtime {
		if companionAgent(launcher.Source) && launcher.Name == launcher.Source && launcher.Agent == launcher.Source && launcher.Assistant && b.discoveredAgyAssistant() != nil {
			cp := launcher
			agyRuntime = &cp
		}
	}
	for _, l := range runtimeextras.ShellLauncherConflicts(runtime, shell) {
		b.mu.Lock()
		b.warnOnce("shell launcher "+l.Name, "runtime %s: launcher %q has the name of a launcher in the login shell, which a start in a terminal host "+"runs instead; a start whose host is %s runs its own", l.Source, l.Name, l.Source)
		b.mu.Unlock()
	}
	runtimeextras.ApplyAgyShellAssistantMetadata(out, agyRuntime, hasDiscoveredAgyWrapperEnv)
	return out
}
func shellLauncherNames() map[string]bool {
	list := mprobe.DefaultDiscovery.List()
	return runtimeextras.ShellLauncherNames(len(list), func(i int) (string, bool) {
		l := list[i]
		return l.Name, l.RuntimeFallback
	})
}

// hello records h's runtime.hello unless another process holds the same runtime id. A ready connection with that id
// and another instance is a second process configured alike: refused with runtime_conflict (one of them needs another
// id). One with the same instance is this process's earlier connection — it reconnected before the node saw the old
// socket close — returned as stale for the caller to close. A runtime that sends no instance (an older SDK) is let in
// as before: the newest connection answers for the id.
//
// The ids in daemons.json (reserved) are the daemons' (daemons.go): a runtime on the socket may not take one, and a
// daemon whose id a runtime on the socket already has stays out until that one leaves (it is dialed again). A daemon's
// link says hello with the config's id and an instance of its own, so its next connection is its own again.
func (b *runtimeRegistry) hello(h *runtimeConn, hello runtimeHello, reserved func(string) bool, preempt func(o *runtimeConn, hello runtimeHello) bool) (stale []*runtimeConn, err error) {
	stale, _, err = b.registerHello(h, hello, reserved, preempt)
	return stale, err
}

func (b *runtimeRegistry) registerHello(h *runtimeConn, hello runtimeHello, reserved func(string) bool, preempt func(o *runtimeConn, hello runtimeHello) bool) (stale []*runtimeConn, replacedSessions []string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	daemon, proc := h.daemon, h.proc
	h.mu.Unlock()
	switch {
	case daemon != "" && hello.Runtime != daemon:
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("daemon %s said hello as %q", daemon, hello.Runtime)}
	case daemon == "" && reserved != nil && reserved(hello.Runtime):
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("runtime id %q is reserved by a daemon in daemons.json; give this runtime another id", hello.Runtime)}
	}
	prevInstance := b.lastInstance[hello.Runtime]
	prevDataDir := b.lastDataDir[hello.Runtime]
	cleanHelloDir := ""
	if d := strings.TrimSpace(hello.DataDir); d != "" {
		cleanHelloDir = filepath.Clean(d)
	}
	staleDirChanged := false
	for _, o := range b.conns {
		if o == h {
			continue
		}
		o.mu.Lock()
		same := o.ready && o.hello.Runtime == hello.Runtime
		instance := o.hello.Instance
		oDir := strings.TrimSpace(o.hello.DataDir)
		onSocket, was, agent := o.daemon == "", o.proc, o.hello.Agent
		o.mu.Unlock()
		if !same {
			continue
		}
		proc = proc.InPlaceOf(was, agent, hello.Runtime)
		if daemon != "" && onSocket {
			return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("runtime id %q is in use by a runtime on this machine's socket", hello.Runtime)}
		}
		if preempt != nil && preempt(o, hello) {
			if instance != "" {
				prevInstance = instance
			}
			if oDir != "" && cleanHelloDir != "" && filepath.Clean(oDir) != cleanHelloDir {
				staleDirChanged = true
			}
			stale = append(stale, o)
			continue
		}
		if instance == "" || hello.Instance == "" {
			continue
		}
		if instance != hello.Instance {
			return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("another process is connected to this node as runtime %q", hello.Runtime)}
		}
		if oDir != "" && cleanHelloDir != "" && filepath.Clean(oDir) != cleanHelloDir {
			staleDirChanged = true
		}
		stale = append(stale, o)
	}
	instChanged := prevInstance != "" && hello.Instance != "" && prevInstance != hello.Instance
	dirChanged := staleDirChanged || (prevDataDir != "" && cleanHelloDir != "" && prevDataDir != cleanHelloDir)
	isDeskHello := isAgyDesktopRuntimeHello(hello)
	drop := map[string]struct{}{}
	if instChanged || dirChanged {
		for _, o := range stale {
			for sid, owner := range b.owner {
				if owner == o {
					drop[sid] = struct{}{}
				}
			}
		}
		for sid, k := range b.known {
			if k.runtime == hello.Runtime {
				if owner := b.owner[sid]; owner == nil || slices.Contains(stale, owner) {
					drop[sid] = struct{}{}
					if isDeskHello || dirChanged {
						delete(b.known, sid)
					}
				}
			}
		}
	}
	if isDeskHello {
		liveRT := map[string]bool{hello.Runtime: true}
		for _, o := range b.conns {
			if o == h || o.superseded || slices.Contains(stale, o) {
				continue
			}
			o.mu.Lock()
			if o.ready && o.hello.Runtime != "" {
				liveRT[o.hello.Runtime] = true
			}
			o.mu.Unlock()
		}
		for sid, k := range b.known {
			if k.runtime == hello.Runtime && (b.owner[sid] == nil || slices.Contains(stale, b.owner[sid]) || k.connSerial != h.serial) {
				delete(b.known, sid)
			} else if isAgyDesktopSessionID(sid) && b.owner[sid] == nil && !liveRT[k.runtime] {
				drop[sid] = struct{}{}
				delete(b.known, sid)
			}
		}
	}
	if len(drop) > 0 {
		replacedSessions = make([]string, 0, len(drop))
		for sid := range drop {
			replacedSessions = append(replacedSessions, sid)
		}
	}
	for _, o := range stale {
		o.superseded = true
		b.drainConnWorkersLocked(o)
	}
	if hello.Instance != "" {
		if b.lastInstance == nil {
			b.lastInstance = map[string]string{}
		}
		b.lastInstance[hello.Runtime] = hello.Instance
	}
	if cleanHelloDir != "" {
		if b.lastDataDir == nil {
			b.lastDataDir = map[string]string{}
		}
		b.lastDataDir[hello.Runtime] = cleanHelloDir
	}
	b.drainConnWorkersLocked(h)
	h.mu.Lock()
	h.acceptHello(hello)
	h.ready, h.proc = true, proc
	h.driverHello = remotedriver.NewNodeHello(h.peer, hello.Runtime, hello.Agent, hello.Name, hello.Caps.Start, hello.Caps.Send, hello.Caps.Interrupt, hello.Caps.Close, hello.Caps.DriverSPI, hello.Driver, h.serial)
	h.capGen++
	h.mu.Unlock()
	if isAgyDesktopRuntimeHello(hello) {
		for sid := range b.unclaimed {
			if isAgyDesktopSessionID(sid) {
				delete(b.unclaimed, sid)
			}
		}
	}
	if isAgyDesktopRuntimeHello(hello) || len(stale) > 0 {
		b.desktopMembershipRev++
	}
	if len(stale) > 0 {
		b.recomputeOwners()
	}
	return stale, replacedSessions, nil
}

func (b *runtimeRegistry) activeInstance(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.byRuntime(id)
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	inst := h.hello.Instance
	h.mu.Unlock()
	return inst, true
}

func (b *runtimeRegistry) unownedSessions(sessions []string) []string {
	if len(sessions) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(sessions))
	for _, sid := range sessions {
		if sid != "" && b.owner[sid] == nil {
			out = append(out, sid)
		}
	}
	return out
}

// markRemoteLocked latches id (or its parent for a subagent) as having belonged to a remote assistant runtime.
// Callers hold b.mu.
func (b *runtimeRegistry) markRemoteLocked(id string) {
	if id == "" {
		return
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	if b.remoteSessions == nil {
		b.remoteSessions = map[string]struct{}{}
	}
	b.remoteSessions[id] = struct{}{}
	if k, ok := b.known[id]; ok {
		k.remoteAgent = true
		b.known[id] = k
	}
}

func (b *runtimeRegistry) markRemote(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	b.markRemoteLocked(id)
	b.mu.Unlock()
}

// remember records that id belongs to h's runtime. Callers hold b.mu and h.mu.
func (b *runtimeRegistry) remember(h *runtimeConn, id string, now time.Time) {
	label := cmp.Or(h.hello.Name, h.hello.Runtime)
	isRemote := b.known[id].remoteAgent || (h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent)
	if _, latched := b.remoteSessions[id]; latched {
		isRemote = true
	}
	if isRemote {
		b.markRemoteLocked(id)
	}
	b.known[id] = knownSession{runtime: h.hello.Runtime, label: label, remoteAgent: isRemote, connSerial: h.serial, profileGen: h.profileGen, at: now}
	delete(b.unclaimed, id)
	if len(b.known) > maxKnown {
		oldest := make([]string, 0, len(b.known))
		for k := range b.known {
			oldest = append(oldest, k)
		}
		sort.Slice(oldest, func(i, j int) bool { return b.known[oldest[i]].at.Before(b.known[oldest[j]].at) })
		for _, k := range oldest[:len(oldest)-maxKnown*3/4] {
			delete(b.known, k)
			if compact := b.compactions[k]; compact != nil && compact.state.State != proto.CompactionRunning {
				delete(b.compactions, k)
			}
		}
	}
}

// byRuntime is the newest ready connection of the runtime with this id, nil when it is not connected. Callers hold b.mu.
func (b *runtimeRegistry) byRuntime(rt string) *runtimeConn {
	var best *runtimeConn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.hello.Runtime == rt
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	return best
}

// connected: a runtime that said hello as rt is connected now.
func (b *runtimeRegistry) connected(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byRuntime(rt) != nil
}

// belongs is the runtime a session belongs to: the connection listing it, else the connected runtime that listed it
// before; known: it belongs to a runtime (connected or not), with that runtime's name. A subagent of a runtime's
// session ("<parent>@<child>", splitRuntimeChild) belongs to the parent's runtime, which answers for it.
//
// A session its runtime no longer lists and names as one of its Claude transcripts instead (unlisted_transcripts: an
// agent archived in Paseo, runtimeunlisted.go) is no longer the runtime's to answer for, whatever it listed before:
// it is a Claude session not running, read from its transcript, which a message has the machine's engine take over
// (continueInRuntime). Sent to the runtime, every call about it was refused until the node restarted and forgot it.
type runtimePeerGen struct {
	c   *runtimeConn
	gen uint64
}

func (b *runtimeRegistry) belongs(id string) (*runtimeConn, string, bool) {
	h, _, label, known := b.belongsGen(id)
	return h, label, known
}

func (b *runtimeRegistry) belongsGen(id string) (h *runtimeConn, gen uint64, label string, known bool) {
	if b == nil || id == "" {
		return nil, 0, "", false
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if o := b.owner[id]; o != nil && !o.superseded && b.conns[o.serial] == o {
		h, known = o, true
	} else if k, ok := b.known[id]; ok && !b.namesUnlisted(k.runtime, id) {
		label, known = k.label, true
		if k.connSerial > 0 {
			if c := b.conns[k.connSerial]; c != nil && !c.superseded {
				c.mu.Lock()
				if c.profileGen == k.profileGen {
					h, gen = c, c.profileGen
				}
				c.mu.Unlock()
				if h != nil {
					return h, gen, label, known
				}
			}
		}
		if isAgyDesktopSessionID(id) {
			if b.hasPreHelloConnLocked(time.Now()) {
				return nil, 0, "", false
			}
			for _, o := range b.conns {
				if !o.superseded && o.isAgyDesktopRuntime() {
					return nil, 0, "", false
				}
			}
			return nil, 0, label, known
		}
		h = b.byRuntime(k.runtime)
	}
	if h != nil {
		h.mu.Lock()
		gen = h.profileGen
		h.mu.Unlock()
	}
	return h, gen, label, known
}

// owns: the session's calls and pushes are h's (it lists the session, or listed or claimed it before).
func (b *runtimeRegistry) owns(h *runtimeConn, id string) bool {
	got, _, _ := b.belongs(id)
	return got != nil && got == h
}

// ownsLive reports whether h currently owns id as an active live session in b.owner (not archived, deleted,
// offline, or closed). Unlike owns, it never falls back to historical b.known records.
func (b *runtimeRegistry) ownsLive(h *runtimeConn, id string) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded || b.owner[id] != h {
		return false
	}
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return false
		default:
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || h.closed[id] {
		return false
	}
	row, ok := h.rowLocked(id)
	return ok && runtimereg.LiveSessionRow(row)
}

// isRemoteSession reports whether id (or any listing/claimed metadata for it) has been associated with a remote
// assistant runtime, failing closed on ambiguous ownership across multiple connections.
func (b *runtimeRegistry) isRemoteSession(id string) bool {
	if b == nil || id == "" {
		return false
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.remoteSessions[id]; ok {
		return true
	}
	if k, ok := b.known[id]; ok && k.remoteAgent {
		return true
	}
	if o := b.owner[id]; o != nil && o.remoteAgent() {
		return true
	}
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		isRemoteConn := h.ready && h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
		hasRow := false
		if isRemoteConn {
			for _, s := range h.sessions {
				if s.SessionID == id {
					hasRow = true
					break
				}
			}
		}
		h.mu.Unlock()
		if hasRow {
			return true
		}
	}
	if k, ok := b.known[id]; ok && !b.namesUnlisted(k.runtime, id) {
		if h := b.byRuntime(k.runtime); h != nil && h.remoteAgent() {
			return true
		}
	}
	return false
}

// claim records that h has the session (it answered for it).
func (b *runtimeRegistry) claim(h *runtimeConn, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	b.remember(h, id, time.Now())
	h.mu.Unlock()
}

func (b *runtimeRegistry) awayErr(label string) error {
	coming := b != nil && b.rejoins != nil && b.rejoins.Coming(label, time.Now())
	return runtimeextras.Away(i18n.En, label, coming)
}

func (b *runtimeRegistry) claimAtGen(h *runtimeConn, id string, isDesktop bool, expectGen uint64) (uint64, error) {
	return b.claimHandoverAtGen(h, nil, id, isDesktop, expectGen)
}

func (b *runtimeRegistry) claimHandoverAtGen(h, from *runtimeConn, id string, isDesktop bool, expectGen uint64) (uint64, error) {
	if b == nil || h == nil {
		return 0, b.awayErr("")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, _, err := b.checkPeerGenLocked(h, isDesktop, expectGen, true); err != nil {
		return 0, err
	}
	if from == nil {
		if b.owner[id] != nil && b.owner[id] != h {
			return 0, b.awayErr(h.label())
		}
	} else if b.owner[id] != nil && b.owner[id] != from {
		return 0, b.awayErr(h.label())
	}
	var memRev uint64
	if isDesktop {
		rev, err := b.checkDesktopClaimLocked(h, from, id, expectGen)
		if err != nil {
			return 0, err
		}
		memRev = rev
	}
	h.mu.Lock()
	if from != nil {
		if _, listed := h.rowLocked(id); listed || h.closed[id] {
			h.mu.Unlock()
			return 0, b.awayErr(h.label())
		}
	}
	b.remember(h, id, time.Now())
	h.mu.Unlock()
	return memRev, nil
}
func (b *runtimeRegistry) checkDesktopClaimLocked(h, from *runtimeConn, id string, expectGen uint64) (uint64, error) {
	if b.hasPreHelloConnLocked(time.Now()) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
		return 0, b.awayErr(rt)
	}
	other, matched := runtimeextras.DesktopClaimPeers(b.listedDesktopPeersByPrefixLocked(id), h, from, func(p runtimePeerGen, c *runtimeConn) bool { return p.c == c }, func(p runtimePeerGen) uint64 { return p.gen }, expectGen)
	if other != 1 || !matched {
		return 0, b.awayErr(h.label())
	}
	return b.desktopMembershipRev, nil
}
func (b *runtimeRegistry) otherConnHasSessionLocked(h *runtimeConn, id string) bool {
	return runtimeextras.AnyOtherConnHasSession(b.conns, h, id, func(o *runtimeConn) bool { return o.superseded }, func(o *runtimeConn, sid string) bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return slices.ContainsFunc(o.sessions, func(row proto.Session) bool { return row.SessionID == sid })
	})
}
func (b *runtimeRegistry) acceptForkID(h *runtimeConn, id string, isDesktop bool, gen, capGen uint64, start runtimebind.Start, bindingFacts, stateBindingFacts func() (ids []string, runtimeID string, dispatch, conflict bool), persist func()) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, _, err := b.checkPeerGenLocked(h, isDesktop, gen, true); err != nil {
		return err
	}
	if b.owner[id] != nil && b.owner[id] != h {
		return b.awayErr(h.label())
	}
	if isDesktop {
		if _, err := b.checkDesktopClaimLocked(h, nil, id, gen); err != nil {
			return err
		}
	}
	var ids, stateIDs []string
	boundRT, dispatch, conflict, stateRT, stateDispatch, stateConflict := "", false, false, "", false, false
	if bindingFacts != nil {
		ids, boundRT, dispatch, conflict = bindingFacts()
	}
	if stateBindingFacts != nil {
		stateIDs, stateRT, stateDispatch, stateConflict = stateBindingFacts()
	}
	if conflict || stateConflict {
		return b.awayErr(h.label())
	}
	strict := start.Readonly()
	if strict {
		if b.roStarts.Refuses(start, id, slices.Concat(ids, stateIDs)...) ||
			b.otherConnHasSessionLocked(h, id) || (boundRT != "" && boundRT != h.id()) || (stateRT != "" && stateRT != h.id()) {
			return b.awayErr(h.label())
		}
	} else {
		if b.roStarts.Pending(ids...) || b.roStarts.Pending(stateIDs...) {
			return b.awayErr(h.label())
		}
		if _, ok := b.roStarts.CheckPlain(start, id, boundRT != "" || stateRT != "" || dispatch || stateDispatch); !ok {
			return b.awayErr(h.label())
		}
	}
	h.mu.Lock()
	if h.superseded || h.profileGen != gen || (strict && h.capGen != capGen) {
		h.mu.Unlock()
		return b.awayErr(h.label())
	}
	b.remember(h, id, time.Now())
	h.mu.Unlock()
	if persist != nil {
		persist()
	}
	return nil
}
func (b *runtimeRegistry) askablePeers(id string) []runtimePeerGen {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if u, ok := b.unclaimed[id]; ok && time.Now().Before(u.until) {
		return nil
	}
	conns := b.readyLocked()
	sort.Slice(conns, func(i, j int) bool { return conns[i].serial > conns[j].serial })
	out := make([]runtimePeerGen, len(conns))
	for i, c := range conns {
		c.mu.Lock()
		out[i] = runtimePeerGen{c: c, gen: c.profileGen}
		c.mu.Unlock()
	}
	return out
}

// unclaim: no runtime had the session; it is not asked about again for a minute. gone: the not-found of the runtime
// whose own id it is, given meanwhile for it (goneOf); nil when none said so.
func (b *runtimeRegistry) unclaim(id string, gone error) { b.unclaimAtGen(id, gone, nil, false) }

func (b *runtimeRegistry) unclaimAtGen(id string, gone error, peers []runtimePeerGen, isDesktop bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.owner[id] != nil {
		return false
	}
	if _, ok := b.known[id]; ok {
		return false
	}
	if isDesktop {
		if b.hasPreHelloConnLocked(now) {
			return false
		}
		if _, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
			return false
		}
	}
	seen := make(map[*runtimeConn]bool, len(peers))
	for _, p := range peers {
		if _, _, err := b.checkPeerGenLocked(p.c, isDesktop, p.gen, true); err != nil {
			return false
		}
		seen[p.c] = true
	}
	if peers != nil {
		for _, c := range b.readyLocked() {
			if isDesktop && !c.isAgyDesktopRuntime() {
				continue
			}
			if !c.quarantined() && !seen[c] {
				return false
			}
		}
	}
	for k, u := range b.unclaimed {
		if now.After(u.until) {
			delete(b.unclaimed, k)
		}
	}
	b.unclaimed[id] = unclaimedID{until: now.Add(time.Minute), gone: gone}
	return true
}

func (b *runtimeRegistry) readyPeers() []runtimePeerGen {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	conns := b.readyLocked()
	out := make([]runtimePeerGen, len(conns))
	for i, c := range conns {
		c.mu.Lock()
		out[i] = runtimePeerGen{c: c, gen: c.profileGen}
		c.mu.Unlock()
	}
	return out
}

// goneOf is the not-found the runtime whose own id it is gave for session id when it was asked lately (unclaim); nil
// when none did, or longer ago than a minute.
func (b *runtimeRegistry) goneOf(id string) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if u, ok := b.unclaimed[id]; ok && u.gone != nil && time.Now().Before(u.until) {
		return u.gone
	}
	return nil
}

// ready are the connections that said hello.
func (b *runtimeRegistry) ready() []*runtimeConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyLocked()
}

func (b *runtimeRegistry) readyLocked() []*runtimeConn {
	var out []*runtimeConn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.ready {
			out = append(out, h)
		}
		h.mu.Unlock()
	}
	return out
}

// renewWatches gives the hub connection served from now on (or none) an empty book and ends the last one's.
func (b *runtimeRegistry) renewWatches() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.watches.Swap(&runtimereg.Watches{}).End()
}

// assistantIn is the connected runtime that runs assistant conversations (caps.assistant in its hello) whose process
// is one of pids, nil when none is.
func (b *runtimeRegistry) assistantIn(pids []int) *runtimeConn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		ok := h.ready && h.hello.Caps.Assistant && h.pid > 0 && slices.Contains(pids, h.pid)
		h.mu.Unlock()
		if ok {
			return h
		}
	}
	return nil
}

func cleanHostPIDs(pids []int) []int {
	return runtimereg.CleanHostPIDs(pids, os.Getpid())
}

// identifyHostPID and hostPIDStillIs capture and verify OS process start identities for reported sibling host
// PIDs so an OS-recycled PID cannot match after the original host exits. Swapped in unit tests when needed.
var (
	identifyHostPID = osproc.Identify
	hostPIDStillIs  = func(id osproc.ProcIdentity, pid int) bool { return id.StillIs(pid) }
)

func identifyHostPIDs(pids []int, prev map[int]osproc.ProcIdentity) map[int]osproc.ProcIdentity {
	return runtimereg.IdentifyPIDs(pids, prev, identifyHostPID, hostPIDStillIs)
}

func hostPIDMatches(pid int, procIDs map[int]osproc.ProcIdentity) bool {
	return runtimereg.PIDMatches(pid, procIDs, hostPIDStillIs)
}

func (b *runtimeRegistry) setHostPIDs(h *runtimeConn, pids []int) {
	if b == nil || h == nil {
		return
	}
	cleaned := cleanHostPIDs(pids)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h {
		return
	}
	h.mu.Lock()
	if h.ready && h.daemon == "" {
		h.hostPIDs = cleaned
		h.hostProcIDs = identifyHostPIDs(cleaned, h.hostProcIDs)
	}
	h.mu.Unlock()
}

// setSessionPIDs records per-session worker OS PIDs reported by a connected local runtime
// (e.g., per-session cursor-agent acp subprocesses) for process-tree caller attribution.
func (b *runtimeRegistry) setSessionPIDs(h *runtimeConn, pids map[string]int) {
	if b == nil || h == nil {
		return
	}
	byPID, pidList := runtimereg.CleanSessionPIDs(pids, os.Getpid(), runtimeIDRe.MatchString)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h {
		return
	}
	h.mu.Lock()
	if h.ready && h.daemon == "" {
		b.processes.Own(h.pid, byPID, func(pid int) []int { return lineage(pid, parentPID) })
		h.sessionPIDs = byPID
		h.sessionProcIDs = identifyHostPIDs(pidList, h.sessionProcIDs)
	}
	h.mu.Unlock()
}

// sessionForPID returns the session ID pinned to a verified per-session worker PID on h, or "".
func (b *runtimeRegistry) sessionForPID(h *runtimeConn, pid int) string {
	if b == nil || h == nil || pid <= 1 {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || h.daemon != "" || len(h.sessionPIDs) == 0 {
		return ""
	}
	sid, ok := h.sessionPIDs[pid]
	if !ok || !hostPIDMatches(pid, h.sessionProcIDs) {
		return ""
	}
	return sid
}

// startsVisitor records that a visitor's session is asked of h now; false when it is not known where it would run.
func (b *runtimeRegistry) StartsVisitor(h *runtimeConn, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && !h.hello.Caps.RemoteAgent && !h.superseded && b.processes.Start(h.proc, id)
}

// visitorsStart asks note of session id's processes, or records with it what became of visitor's start id.
func (b *runtimeRegistry) VisitorsStart(note func(s *nodekit.SessionProcesses, id string), id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	note(&b.processes, id)
}

// strayOf is nodekit.SessionProcesses.StrayOf.
func (b *runtimeRegistry) strayOf(session string) (stray string) {
	if b != nil && session != "" {
		b.VisitorsStart(func(s *nodekit.SessionProcesses, id string) { stray = s.StrayOf(id) }, session)
	}
	return stray
}

// ownerOfProcess is the session that process pid alone runs, and its runtime's process, as nodekit.SessionProcesses says.
func (b *runtimeRegistry) ownerOfProcess(pid int) (session string, runtime int) {
	if b == nil {
		return "", 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.processes.OwnerOf(pid)
}

// recordProcessesLocked records where h's sessions run, before its list is seen. Callers hold b.mu.
func (b *runtimeRegistry) recordProcessesLocked(h *runtimeConn, rows []proto.Session) {
	h.mu.Lock()
	pid, proc, own := h.pid, h.proc, nodekit.OwnPi(h.hello.Agent, h.hello.Runtime)
	h.mu.Unlock()
	b.processes.List(proc, own, func(add func([]proto.Session)) {
		if h.mu.Lock(); !h.guestIsolationLocked() { // else each of its sessions has a process of its own, which it attests
			add(rows)
		}
		h.mu.Unlock()
		for _, o := range b.conns {
			if o.mu.Lock(); o != h && !o.superseded && o.pid == pid {
				add(o.sessions)
			}
			o.mu.Unlock()
		}
	})
}

// runsIn is the process session id runs in, as nodekit.SessionProcesses.Where says; kept is what its record says.
func (b *runtimeRegistry) RunsIn(id, kept string) (where string) {
	if b != nil {
		b.VisitorsStart(func(s *nodekit.SessionProcesses, id string) { where = s.Where(id, kept) }, id)
	}
	return where
}

func (b *runtimeRegistry) pidOf(runtime string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimeConnPID(b.byRuntime(runtime))
}

// localIn is the connected local (non-daemon) runtime whose process (or verified sibling host PID
// or per-session worker PID) is a strict ancestor of pids[0], along with its index in pids,
// or (nil, -1) when none is.
// When more than one runtime appears in pids, the closest ancestor (smallest index > 0, then newest serial) wins.
func (b *runtimeRegistry) localIn(pids []int) (*runtimeConn, int) {
	if b == nil || len(pids) < 2 {
		return nil, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	bestIdx := -1
	consider := func(h *runtimeConn, rpid int) {
		if rpid <= 0 {
			return
		}
		if idx := slices.Index(pids, rpid); idx > 0 && (bestIdx < 0 || idx < bestIdx || (idx == bestIdx && h.serial > best.serial)) {
			best, bestIdx = h, idx
		}
	}
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		ok := h.ready && h.daemon == ""
		rpid := h.pid
		hosts := slices.Clone(h.hostPIDs)
		var hostProcIDs map[int]osproc.ProcIdentity
		if len(h.hostProcIDs) > 0 {
			hostProcIDs = make(map[int]osproc.ProcIdentity, len(h.hostProcIDs))
			for k, v := range h.hostProcIDs {
				hostProcIDs[k] = v
			}
		}
		var sessPIDs []int
		var sessProcIDs map[int]osproc.ProcIdentity
		if len(h.sessionPIDs) > 0 {
			sessPIDs = make([]int, 0, len(h.sessionPIDs))
			for sp := range h.sessionPIDs {
				sessPIDs = append(sessPIDs, sp)
			}
			if len(h.sessionProcIDs) > 0 {
				sessProcIDs = make(map[int]osproc.ProcIdentity, len(h.sessionProcIDs))
				for k, v := range h.sessionProcIDs {
					sessProcIDs[k] = v
				}
			}
		}
		h.mu.Unlock()
		if !ok {
			continue
		}
		consider(h, rpid)
		for _, hp := range hosts {
			if !hostPIDMatches(hp, hostProcIDs) {
				continue
			}
			consider(h, hp)
		}
		for _, sp := range sessPIDs {
			if !hostPIDMatches(sp, sessProcIDs) {
				continue
			}
			consider(h, sp)
		}
	}
	return best, bestIdx
}

// localAgyDesktopIn matches a connected local Antigravity Desktop runtime against externally discovered
// desktop host PIDs (hub_<port>.json) when the companion has not explicitly reported runtime.host_pids.
func (b *runtimeRegistry) localAgyDesktopIn(pids, hostPIDs []int) (*runtimeConn, int) {
	if b == nil || len(pids) < 2 || len(hostPIDs) == 0 {
		return nil, -1
	}
	bestIdx := -1
	for _, hp := range hostPIDs {
		if hp <= 1 {
			continue
		}
		if idx := slices.Index(pids, hp); idx > 0 && (bestIdx < 0 || idx < bestIdx) {
			bestIdx = idx
		}
	}
	if bestIdx < 0 {
		return nil, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		ok := h.ready && h.daemon == "" && len(h.hostPIDs) == 0 && (h.hello.Runtime == agyDesktopRuntimeID || h.hello.Agent == agyDesktopRuntimeID)
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	if best == nil {
		return nil, -1
	}
	return best, bestIdx
}

// uniqueLiveSessionWithSuffix returns the single active session currently owned by h in b.owner whose ID ends
// with suffix, or "" if none or more than one matches. Unlike uniqueSessionWithSuffix, it never falls back to
// historical b.known records and ignores offline, archived, deleted, or closed rows.
func (b *runtimeRegistry) uniqueLiveSessionWithSuffix(h *runtimeConn, suffix string) string {
	if b == nil || h == nil || suffix == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return ""
	}
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return ""
		default:
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready {
		return ""
	}
	found := ""
	for id, owner := range b.owner {
		if owner != h || !strings.HasSuffix(id, suffix) || h.closed[id] {
			continue
		}
		row, ok := h.rowLocked(id)
		if !ok || !runtimereg.LiveSessionRow(row) {
			continue
		}
		if found != "" && found != id {
			return ""
		}
		found = id
	}
	return found
}

// uniqueSessionWithSuffix returns the single session owned by h whose ID ends with suffix,
// or "" if none or more than one matches.
func (b *runtimeRegistry) uniqueSessionWithSuffix(h *runtimeConn, suffix string) string {
	if b == nil || h == nil || suffix == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	found := ""
	consider := func(id string) bool {
		if !strings.HasSuffix(id, suffix) {
			return true
		}
		if found != "" && found != id {
			found = ""
			return false
		}
		found = id
		return true
	}
	for id, owner := range b.owner {
		if owner == h && !consider(id) {
			return ""
		}
	}
	h.mu.Lock()
	rt := h.hello.Runtime
	h.mu.Unlock()
	if rt != "" && b.byRuntime(rt) == h {
		for id, k := range b.known {
			if k.runtime == rt && b.owner[id] == nil && !b.namesUnlisted(rt, id) {
				if !consider(id) {
					return ""
				}
			}
		}
	}
	return found
}

func (b *runtimeRegistry) clearAssistantPIDs() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		h.mu.Lock()
		for id, wpid := range h.assistantPIDs {
			attested := h.attestedPIDs[id].pid == wpid
			procID := h.assistantProcIDs[id]
			if attested && h.attestedPIDs[id].procID.Start != "" {
				procID = h.attestedPIDs[id].procID
			}
			b.recordClosedWorkerLocked(h.pid, h.procID, id, wpid, procID, false, attested)
		}
		h.assistantPIDs = nil
		h.assistantProcIDs = nil
		h.mu.Unlock()
	}
}

func (b *runtimeRegistry) setAssistantPIDs(h *runtimeConn, reports map[string]int, isAssistant func(string) bool) {
	h.mu.Lock()
	pid := h.pid
	ready := h.ready && h.hello.Caps.Assistant
	h.mu.Unlock()
	if !ready || pid <= 0 {
		return
	}
	verified := make(map[string]int)
	verifiedProcIDs := make(map[string]osproc.ProcIdentity)
	counts := make(map[int]int)
	// A process reported for two sessions is shared, even when one of those
	// sessions is an ordinary Agent. Never grant it assistant authority.
	for _, worker := range reports {
		counts[worker]++
	}
	for id, worker := range reports {
		if counts[worker] == 1 && runtimeSessionID(id) && strictDescendant(worker, pid, parentPID) && isAssistant(id) {
			verified[id] = worker
			verifiedProcIDs[id] = osproc.Identify(worker)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return
	}
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return
		default:
		}
	}
	otherPIDs := b.otherConnWorkerPIDsLocked(h)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready && h.hello.Caps.Assistant && h.pid == pid {
		// Protect synchronously attested workers against racing runtime.assistant_pids snapshots and never let a
		// later snapshot reassign an attested worker PID to another session. Drop an attested entry once it is
		// omitted or replaced by a different reported PID and its original OS process instance is gone/no longer a
		// descendant of this runtime (including OS PID reuse detection via osproc.ProcIdentity).
		attestedByPID := make(map[int]string, len(h.attestedPIDs))
		for id, entry := range h.attestedPIDs {
			alive := (entry.procID.Start != "" && entry.procID.StillIs(entry.pid)) ||
				(entry.procID.Start == "" && strictDescendant(entry.pid, pid, parentPID))
			reported, listed := reports[id]
			if (!listed || reported != entry.pid) && !alive {
				delete(h.attestedPIDs, id)
				continue
			}
			attestedByPID[entry.pid] = id
		}
		for wpid, entry := range b.closedWorkers {
			if !closedWorkerAlive(wpid, entry, parentPID) {
				delete(b.closedWorkers, wpid)
			}
		}
		for id, wpid := range h.assistantPIDs {
			if wpid <= 0 {
				continue
			}
			procID := h.assistantProcIDs[id]
			alive := (procID.Start != "" && procID.StillIs(wpid)) ||
				(procID.Start == "" && strictDescendant(wpid, pid, parentPID))
			if alive {
				if _, taken := attestedByPID[wpid]; !taken {
					attestedByPID[wpid] = id
				}
			}
		}
		for id, worker := range verified {
			if _, taken := otherPIDs[worker]; taken {
				delete(verified, id)
				delete(verifiedProcIDs, id)
				continue
			}
			if owner, taken := attestedByPID[worker]; taken && owner != id {
				delete(verified, id)
				delete(verifiedProcIDs, id)
				continue
			}
			if closed, wasClosed := b.closedWorkers[worker]; wasClosed {
				if cur, hasAttested := h.attestedPIDs[id]; hasAttested && cur.pid > 0 && cur.pid != worker {
					delete(verified, id)
					delete(verifiedProcIDs, id)
					continue
				}
				if closed.revoked || closed.session != id || !closedWorkerSameRuntime(closed, pid, h.procID) {
					delete(verified, id)
					delete(verifiedProcIDs, id)
					continue
				}
				delete(b.closedWorkers, worker)
				if closed.procID.Start != "" {
					verifiedProcIDs[id] = closed.procID
				}
				if closed.attested {
					if h.attestedPIDs == nil {
						h.attestedPIDs = map[string]attestedWorker{}
					}
					h.attestedPIDs[id] = attestedWorker{pid: worker, procID: verifiedProcIDs[id]}
				}
			}
		}
		for id, wpid := range h.assistantPIDs {
			if wpid > 0 && verified[id] != wpid {
				attested := h.attestedPIDs[id].pid == wpid
				procID := h.assistantProcIDs[id]
				if attested && h.attestedPIDs[id].procID.Start != "" {
					procID = h.attestedPIDs[id].procID
				}
				b.recordClosedWorkerLocked(pid, h.procID, id, wpid, procID, false, attested)
			}
		}
		h.assistantPIDs = verified
		h.assistantProcIDs = verifiedProcIDs
	}
}

func (b *runtimeRegistry) nowOriginLocked() time.Time {
	if b != nil && b.originNow != nil {
		return b.originNow()
	}
	return time.Now()
}

func (b *runtimeRegistry) originTTLLocked() time.Duration {
	if b != nil && b.originStartTTL > 0 {
		return b.originStartTTL
	}
	return runtimereg.DefaultOriginStartTTL
}

func (b *runtimeRegistry) originQueueTTLLocked() time.Duration {
	if b != nil && b.originQueuedTTL > 0 {
		return b.originQueuedTTL
	}
	return runtimereg.DefaultOriginQueuedTTL
}

func (b *runtimeRegistry) pruneIdleOriginEpochsLocked() {
	if len(b.originEpoch) <= runtimereg.MaxOriginEpochs {
		return
	}
	active := make(map[string]struct{}, len(b.originStarts)+len(b.guestStarts)+len(b.owner))
	for _, rec := range b.originStarts {
		if rec != nil && rec.ExpectedSession() != "" {
			active[rec.ExpectedSession()] = struct{}{}
		}
	}
	for _, rec := range b.guestStarts {
		if rec != nil && rec.ExpectedSession() != "" {
			active[rec.ExpectedSession()] = struct{}{}
		}
	}
	for sid := range b.owner {
		active[sid] = struct{}{}
	}
	for len(b.originEpoch) > runtimereg.MaxOriginEpochs {
		var oldestID string
		var oldestEpoch uint64
		for sid, ep := range b.originEpoch {
			if _, keep := active[sid]; keep {
				continue
			}
			if oldestID == "" || ep < oldestEpoch {
				oldestID, oldestEpoch = sid, ep
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.originEpoch, oldestID)
	}
}

func runtimeConnIdentity(h *runtimeConn) (rtID string, pid int, procID osproc.ProcIdentity) {
	if h == nil {
		return "", 0, osproc.ProcIdentity{}
	}
	h.mu.Lock()
	rtID, pid, procID = h.hello.Runtime, h.pid, h.procID
	h.mu.Unlock()
	return rtID, pid, procID
}

func runtimeConnMatchesIdentity(c, target *runtimeConn, rtID string, pid int, procID osproc.ProcIdentity) bool {
	if target == nil || c == target {
		return true
	}
	if c == nil {
		return false
	}
	c.mu.Lock()
	cID, cPID, cProcID := c.hello.Runtime, c.pid, c.procID
	c.mu.Unlock()
	if rtID != "" && cID == rtID {
		return true
	}
	return pid > 0 && closedWorkerSameRuntime(closedAssistantWorker{runtimePID: pid, runtimeProcID: procID}, cPID, cProcID)
}

// tokenHostMatch reports whether a revoked token's connection is h (or the
// same runtime identity when h is nil).
func tokenHostMatch(rec *runtimereg.PendingToken[*runtimeConn], h *runtimeConn, hID string, hPID int, hProcID osproc.ProcIdentity) bool {
	return h == nil || runtimeConnMatchesIdentity(rec.Host(), h, hID, hPID, hProcID)
}

func (b *runtimeRegistry) revokeOriginStartsForSessionLocked(h *runtimeConn, sessionID string) {
	if sessionID == "" {
		return
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	runtimereg.RevokeForSession(b.originStarts, sessionID, func(rec *runtimereg.PendingToken[*runtimeConn]) bool {
		return tokenHostMatch(rec, h, hID, hPID, hProcID)
	})
	b.originEpoch, b.originRevokeSeq = runtimereg.BumpEpoch(b.originEpoch, b.originRevokeSeq, sessionID)
	b.pruneIdleOriginEpochsLocked()
}

func (b *runtimeRegistry) revokeOriginStartsForSession(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
}

func (b *runtimeRegistry) originEpochMatches(sessionID string, epoch uint64) bool {
	if b == nil || sessionID == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.EpochMatches(b.originEpoch, sessionID, epoch)
}

func (b *runtimeRegistry) beginOriginStart(h *runtimeConn, token, origin, launcher, cwd, expectedSessionID string) *runtimereg.PendingToken[*runtimeConn] {
	return b.beginOriginStartWithOptions(h, token, origin, launcher, cwd, expectedSessionID, false)
}

func (b *runtimeRegistry) beginOriginStartTransition(h *runtimeConn, token, origin, launcher, cwd, expectedSessionID string) *runtimereg.PendingToken[*runtimeConn] {
	return b.beginOriginStartWithOptions(h, token, origin, launcher, cwd, expectedSessionID, true)
}

func (b *runtimeRegistry) beginOriginStartWithOptions(h *runtimeConn, token, origin, launcher, cwd, expectedSessionID string, allowTransition bool) *runtimereg.PendingToken[*runtimeConn] {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowOriginLocked()
	var epoch uint64
	if expectedSessionID != "" {
		epoch = b.originEpoch[expectedSessionID]
	}
	rec := runtimereg.NewToken(h, token, origin, launcher, cwd, "", nil, "", expectedSessionID, allowTransition, epoch, now, b.originTTLLocked())
	if b.originStarts == nil {
		b.originStarts = map[string]*runtimereg.PendingToken[*runtimeConn]{}
	}
	runtimereg.Begin(b.originStarts, rec, now)
	return rec
}

func (b *runtimeRegistry) endOriginStart(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.End(b.originStarts, token)
}

func (b *runtimeRegistry) abortOriginStart(rec *runtimereg.PendingToken[*runtimeConn]) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.Abort(b.originStarts, rec)
}

func (b *runtimeRegistry) abortOriginStartIfUnattested(rec *runtimereg.PendingToken[*runtimeConn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AbortIfUnattested(b.originStarts, rec)
}

func (b *runtimeRegistry) releaseOriginStartRecForCall(rec *runtimereg.PendingToken[*runtimeConn], queued bool, err error) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.ReleaseForCall(b.originStarts, rec, queued, err, b.nowOriginLocked(), b.originQueueTTLLocked(), b.originTTLLocked())
}

func (b *runtimeRegistry) consumeOriginStart(h *runtimeConn, token, origin, sessionID string) (*runtimereg.PendingToken[*runtimeConn], error) {
	if b == nil || h == nil || token == "" {
		return nil, fmt.Errorf("invalid origin_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.ConsumeOrigin(b.originStarts, h, token, origin, sessionID, b.nowOriginLocked())
}

func (b *runtimeRegistry) recordOriginAttested(rec *runtimereg.PendingToken[*runtimeConn], sessionID string) bool {
	if b == nil || rec == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.RecordAttested(rec, sessionID)
}

func (b *runtimeRegistry) attestedSessionOf(rec *runtimereg.PendingToken[*runtimeConn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AttestedSession(rec)
}

func (b *runtimeRegistry) revokeGuestStartsForSessionLocked(h *runtimeConn, sessionID string) {
	if sessionID == "" {
		return
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	runtimereg.RevokeForSession(b.guestStarts, sessionID, func(rec *runtimereg.PendingToken[*runtimeConn]) bool {
		return tokenHostMatch(rec, h, hID, hPID, hProcID)
	})
	b.originEpoch, b.originRevokeSeq = runtimereg.BumpEpoch(b.originEpoch, b.originRevokeSeq, sessionID)
	b.pruneIdleOriginEpochsLocked()
}

func (b *runtimeRegistry) revokeGuestStartsForSession(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeGuestStartsForSessionLocked(h, sessionID)
}

func (b *runtimeRegistry) beginGuestStart(h *runtimeConn, token, kind string, tools []string, launcher, cwd, roomSessionID, expectedSessionID string) *runtimereg.PendingToken[*runtimeConn] {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowOriginLocked()
	if b.guestStarts == nil {
		b.guestStarts = map[string]*runtimereg.PendingToken[*runtimeConn]{}
	}
	var epoch uint64
	if expectedSessionID != "" {
		epoch = b.originEpoch[expectedSessionID]
	}
	rec := runtimereg.NewToken(h, token, "", launcher, cwd, strings.TrimSpace(kind), runtimereg.CanonicalTools(tools), roomSessionID, expectedSessionID, false, epoch, now, b.originTTLLocked())
	runtimereg.Begin(b.guestStarts, rec, now)
	return rec
}

func (b *runtimeRegistry) endGuestStart(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.End(b.guestStarts, token)
}

func (b *runtimeRegistry) abortGuestStart(rec *runtimereg.PendingToken[*runtimeConn]) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.Abort(b.guestStarts, rec)
}

func (b *runtimeRegistry) AbortGuestStartIfUnattested(rec *runtimereg.PendingToken[*runtimeConn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AbortIfUnattested(b.guestStarts, rec)
}

func (b *runtimeRegistry) releaseGuestStartRecForCall(rec *runtimereg.PendingToken[*runtimeConn], queued bool, err error) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.ReleaseForCall(b.guestStarts, rec, queued, err, b.nowOriginLocked(), b.originQueueTTLLocked(), b.originTTLLocked())
}

func (b *runtimeRegistry) consumeGuestStart(h *runtimeConn, token, kind string, tools []string, sessionID string) (*runtimereg.PendingToken[*runtimeConn], error) {
	if b == nil || h == nil || token == "" {
		return nil, fmt.Errorf("invalid guest_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.ConsumeGuest(b.guestStarts, h, token, kind, tools, sessionID, b.nowOriginLocked())
}

func (b *runtimeRegistry) recordGuestAttested(rec *runtimereg.PendingToken[*runtimeConn], sessionID string) bool {
	if b == nil || rec == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.RecordAttested(rec, sessionID)
}

func (b *runtimeRegistry) AttestedGuestSessionOf(rec *runtimereg.PendingToken[*runtimeConn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AttestedSession(rec)
}

// bindAttestedAssistantWorker synchronously binds a session's verified worker PID (with OS process identity to
// defeat PID reuse) on h and claims ownership of sessionID before the companion loads MCP servers, closing the
// pre-tool startup window. When requireFresh is true, ownership/known-session conflicts are rejected atomically under b.mu.
func (b *runtimeRegistry) bindAttestedAssistantWorker(h *runtimeConn, sessionID string, workerPID int, requireFresh bool) error {
	return b.bindAttestedAssistantWorkerWithEpoch(h, sessionID, workerPID, requireFresh, false, 0)
}

func (b *runtimeRegistry) bindAttestedAssistantWorkerWithEpoch(h *runtimeConn, sessionID string, workerPID int, requireFresh, checkEpoch bool, expectedEpoch uint64) error {
	return b.bindAttestedAssistantWorkerChecked(h, sessionID, workerPID, requireFresh, checkEpoch, expectedEpoch, nil)
}

func (b *runtimeRegistry) bindAttestedAssistantWorkerChecked(h *runtimeConn, sessionID string, workerPID int, requireFresh, checkEpoch bool, expectedEpoch uint64, aborted *bool) error {
	if b == nil || h == nil || !runtimeSessionID(sessionID) || workerPID <= 0 {
		return fmt.Errorf("invalid worker binding")
	}
	procID := osproc.Identify(workerPID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return fmt.Errorf("runtime connection closed")
	}
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return fmt.Errorf("runtime connection closed")
		default:
		}
	}
	if aborted != nil && *aborted {
		return errOriginTokenRevoked
	}
	if checkEpoch && b.originEpoch[sessionID] != expectedEpoch {
		return errOriginTokenRevoked
	}
	if requireFresh {
		if _, owned := b.owner[sessionID]; owned {
			return errAttestedSessionConflict
		}
		if _, known := b.known[sessionID]; known {
			return errAttestedSessionConflict
		}
	}
	otherPIDs := b.otherConnWorkerPIDsLocked(h)
	if owner, taken := otherPIDs[workerPID]; taken {
		return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, owner)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || !h.hello.Caps.Assistant {
		return fmt.Errorf("runtime is not an assistant host")
	}
	for other, entry := range h.attestedPIDs {
		if other != sessionID && entry.pid == workerPID {
			if entry.procID.Start != "" && !entry.procID.StillIs(entry.pid) {
				delete(h.attestedPIDs, other)
				if h.assistantPIDs[other] == entry.pid {
					delete(h.assistantPIDs, other)
					delete(h.assistantProcIDs, other)
				}
				continue
			}
			return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, other)
		}
	}
	for other, pid := range h.assistantPIDs {
		if other != sessionID && pid == workerPID {
			if procID := h.assistantProcIDs[other]; procID.Start != "" && !procID.StillIs(pid) {
				delete(h.assistantPIDs, other)
				delete(h.assistantProcIDs, other)
				continue
			}
			return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, other)
		}
	}
	if closed, ok := b.closedWorkers[workerPID]; ok {
		if !closedWorkerAlive(workerPID, closed, parentPID) {
			delete(b.closedWorkers, workerPID)
		} else if closed.revoked || closed.session != sessionID || !closedWorkerSameRuntime(closed, h.pid, h.procID) {
			return fmt.Errorf("worker_pid %d belongs to closed session %s", workerPID, closed.session)
		} else {
			delete(b.closedWorkers, workerPID)
		}
	}
	if prev, ok := h.attestedPIDs[sessionID]; ok && prev.pid > 0 && prev.pid != workerPID {
		b.recordClosedWorkerLocked(h.pid, h.procID, sessionID, prev.pid, prev.procID, true, true)
	}
	if prevPID, ok := h.assistantPIDs[sessionID]; ok && prevPID > 0 && prevPID != workerPID {
		attested := h.attestedPIDs[sessionID].pid == prevPID
		prevProcID := h.assistantProcIDs[sessionID]
		if attested && h.attestedPIDs[sessionID].procID.Start != "" {
			prevProcID = h.attestedPIDs[sessionID].procID
		}
		b.recordClosedWorkerLocked(h.pid, h.procID, sessionID, prevPID, prevProcID, true, attested)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && wpid != workerPID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
	if h.attestedPIDs == nil {
		h.attestedPIDs = map[string]attestedWorker{}
	}
	if h.assistantPIDs == nil {
		h.assistantPIDs = map[string]int{}
	}
	if h.assistantProcIDs == nil {
		h.assistantProcIDs = map[string]osproc.ProcIdentity{}
	}
	h.attestedPIDs[sessionID] = attestedWorker{pid: workerPID, procID: procID}
	h.assistantPIDs[sessionID] = workerPID
	h.assistantProcIDs[sessionID] = procID
	b.remember(h, sessionID, time.Now())
	return nil
}

// otherConnWorkerPIDsLocked returns worker PIDs currently owned by any connection other than exclude.
// Callers must hold b.mu and must not hold any runtimeConn.mu.
func (b *runtimeRegistry) otherConnWorkerPIDsLocked(exclude *runtimeConn) map[int]string {
	out := make(map[int]string)
	for _, o := range b.conns {
		if o == exclude {
			continue
		}
		o.mu.Lock()
		for id, entry := range o.attestedPIDs {
			if entry.pid > 0 && (entry.procID.Start == "" || entry.procID.StillIs(entry.pid)) {
				out[entry.pid] = id
			}
		}
		for id, wpid := range o.assistantPIDs {
			if wpid <= 0 {
				continue
			}
			if procID := o.assistantProcIDs[id]; procID.Start != "" && !procID.StillIs(wpid) {
				continue
			}
			if _, exists := out[wpid]; !exists {
				out[wpid] = id
			}
		}
		o.mu.Unlock()
	}
	return out
}

// drainConnWorkersLocked moves all attested and reported assistant worker PIDs on c into b.closedWorkers and clears
// c's active worker maps. Callers must hold b.mu and must not hold c.mu.
func (b *runtimeRegistry) drainConnWorkersLocked(c *runtimeConn) {
	if b == nil || c == nil {
		return
	}
	c.mu.Lock()
	for id, entry := range c.attestedPIDs {
		b.recordClosedWorkerLocked(c.pid, c.procID, id, entry.pid, entry.procID, false, true)
	}
	for id, wpid := range c.assistantPIDs {
		attested := c.attestedPIDs[id].pid == wpid
		procID := c.assistantProcIDs[id]
		if attested && c.attestedPIDs[id].procID.Start != "" {
			procID = c.attestedPIDs[id].procID
		}
		b.recordClosedWorkerLocked(c.pid, c.procID, id, wpid, procID, false, attested)
	}
	c.assistantPIDs = nil
	c.assistantProcIDs = nil
	c.attestedPIDs = nil
	c.mu.Unlock()
}

func (b *runtimeRegistry) drainWorkersToClosed(c *runtimeConn) {
	if b == nil || c == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.drainConnWorkersLocked(c)
}

// demoteAttestedWorker clears the attested inbox-worker binding after a session leaves origin:inbox, while preserving
// any newer ordinary worker PID already reported in h.assistantPIDs.
func (b *runtimeRegistry) demoteAttestedWorker(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
	demoteOne := func(c *runtimeConn) {
		c.mu.Lock()
		if prev, ok := c.attestedPIDs[sessionID]; ok {
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, prev.pid, prev.procID, true, true)
			delete(c.attestedPIDs, sessionID)
			if prev.pid > 0 && c.assistantPIDs[sessionID] == prev.pid {
				delete(c.assistantPIDs, sessionID)
				delete(c.assistantProcIDs, sessionID)
			}
		}
		c.mu.Unlock()
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	demotedH := false
	for _, c := range b.conns {
		if runtimeConnMatchesIdentity(c, h, hID, hPID, hProcID) {
			if c == h {
				demotedH = true
			}
			demoteOne(c)
		}
	}
	if h != nil && !demotedH {
		demoteOne(h)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
}

func closedWorkerAlive(wpid int, entry closedAssistantWorker, parent func(int) (int, error)) bool {
	return runtimereg.WorkerAlive(wpid, entry.runtimePID, entry.procID, entry.runtimeProcID, parent, strictDescendant)
}

func closedWorkerSameRuntime(entry closedAssistantWorker, runtimePID int, runtimeProcID osproc.ProcIdentity) bool {
	return runtimereg.SameRuntime(runtimePID, runtimeProcID, entry.runtimePID, entry.runtimeProcID)
}

// recordClosedWorkerLocked records a still-alive worker PID in b.closedWorkers. Callers must hold b.mu.
// Existing live entries are never overwritten with a different session and revoked=true/attested=true are never downgraded.
func (b *runtimeRegistry) recordClosedWorkerLocked(runtimePID int, runtimeProcID osproc.ProcIdentity, sessionID string, wpid int, procID osproc.ProcIdentity, revoked, attested bool) {
	if b == nil || sessionID == "" || wpid <= 0 || runtimePID <= 0 {
		return
	}
	verifiedByProcID := procID.Start != "" && procID.StillIs(wpid)
	if !verifiedByProcID {
		if procID.Start != "" {
			return
		}
		if !strictDescendant(wpid, runtimePID, parentPID) {
			return
		}
		if runtimeProcID.Start != "" && !runtimeProcID.StillIs(runtimePID) {
			return
		}
		procID = osproc.Identify(wpid)
	}
	if prev, saved := b.closedWorkers[wpid]; saved && closedWorkerAlive(wpid, prev, parentPID) {
		changed := false
		if revoked && !prev.revoked {
			prev.revoked = true
			changed = true
		}
		if attested && !prev.attested {
			prev.attested = true
			changed = true
		}
		if procID.Start != "" && prev.procID.Start == "" {
			prev.procID = procID
			changed = true
		}
		if changed {
			b.closedWorkers[wpid] = prev
		}
		return
	}
	if runtimeProcID.Start == "" {
		runtimeProcID = osproc.Identify(runtimePID)
	}
	if b.closedWorkers == nil {
		b.closedWorkers = map[int]closedAssistantWorker{}
	}
	b.closedWorkers[wpid] = closedAssistantWorker{
		runtimePID:    runtimePID,
		runtimeProcID: runtimeProcID,
		session:       sessionID,
		procID:        procID,
		revoked:       revoked,
		attested:      attested,
	}
}

func (b *runtimeRegistry) clearAttestedWorker(h *runtimeConn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
	b.revokeGuestStartsForSessionLocked(h, sessionID)
	clearOne := func(c *runtimeConn) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if entry, ok := c.attestedPIDs[sessionID]; ok {
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, entry.pid, entry.procID, true, true)
		}
		if wpid, ok := c.assistantPIDs[sessionID]; ok {
			attested := c.attestedPIDs[sessionID].pid == wpid
			procID := c.assistantProcIDs[sessionID]
			if attested && c.attestedPIDs[sessionID].procID.Start != "" {
				procID = c.attestedPIDs[sessionID].procID
			}
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, wpid, procID, true, attested)
		}
		delete(c.attestedPIDs, sessionID)
		delete(c.assistantPIDs, sessionID)
		delete(c.assistantProcIDs, sessionID)
	}
	hID, hPID, hProcID := runtimeConnIdentity(h)
	clearedH := false
	for _, c := range b.conns {
		if runtimeConnMatchesIdentity(c, h, hID, hPID, hProcID) {
			if c == h {
				clearedH = true
			}
			clearOne(c)
		}
	}
	if h != nil && !clearedH {
		clearOne(h)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
}

// clearAttestedWorkerPID removes a specific workerPID binding rolled back after a late TOCTOU rejection without
// disturbing a newer ordinary worker PID already reported for sessionID.
func (b *runtimeRegistry) clearAttestedWorkerPID(h *runtimeConn, sessionID string, workerPID int) {
	if b == nil || h == nil || sessionID == "" || workerPID <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hID, hPID, hProcID := runtimeConnIdentity(h)
	var procID osproc.ProcIdentity
	clearConnPID := func(c *runtimeConn) {
		c.mu.Lock()
		if entry, ok := c.attestedPIDs[sessionID]; ok && entry.pid == workerPID {
			if procID.Start == "" {
				procID = entry.procID
			}
			delete(c.attestedPIDs, sessionID)
		}
		if c.assistantPIDs[sessionID] == workerPID {
			if procID.Start == "" {
				procID = c.assistantProcIDs[sessionID]
			}
			delete(c.assistantPIDs, sessionID)
			delete(c.assistantProcIDs, sessionID)
		}
		c.mu.Unlock()
	}
	clearedH := false
	for _, c := range b.conns {
		if runtimeConnMatchesIdentity(c, h, hID, hPID, hProcID) {
			if c == h {
				clearedH = true
			}
			clearConnPID(c)
		}
	}
	if !clearedH {
		clearConnPID(h)
	}
	if entry, ok := b.closedWorkers[workerPID]; ok && entry.session == sessionID {
		if procID.Start == "" {
			procID = entry.procID
		}
		if !entry.revoked || !entry.attested {
			entry.revoked = true
			entry.attested = true
			b.closedWorkers[workerPID] = entry
		}
	}
	b.recordClosedWorkerLocked(hPID, hProcID, sessionID, workerPID, procID, true, true)
}

type runtimeAssistantWorker struct {
	host            *runtimeConn
	runtimePID, pid int
	procID          osproc.ProcIdentity
	session         string
	closed          bool
	revoked         bool
}

type closedAssistantWorker struct {
	runtimePID    int
	runtimeProcID osproc.ProcIdentity
	session       string
	procID        osproc.ProcIdentity
	revoked       bool
	attested      bool
}

func (b *runtimeRegistry) assistantWorkers() []runtimeAssistantWorker {
	return b.assistantWorkersFiltered(false, true, parentPID)
}

// closedAssistantWorkers returns only still-alive workers recorded in b.closedWorkers that are not currently active.
func (b *runtimeRegistry) closedAssistantWorkers() []runtimeAssistantWorker {
	return b.assistantWorkersFiltered(true, false, parentPID)
}

// allAssistantWorkers returns active assistant/guest workers plus any recently cleared worker whose OS process is
// still alive under the runtime, preventing a closing or revoked guest worker from impersonating Owner Assistant.
func (b *runtimeRegistry) allAssistantWorkers() []runtimeAssistantWorker {
	return b.assistantWorkersFiltered(true, true, parentPID)
}

func (b *runtimeRegistry) allAssistantWorkersWithParent(parent func(int) (int, error)) []runtimeAssistantWorker {
	if parent == nil {
		parent = parentPID
	}
	return b.assistantWorkersFiltered(true, true, parent)
}

func (b *runtimeRegistry) assistantWorkersFiltered(includeClosed, includeActive bool, parent func(int) (int, error)) []runtimeAssistantWorker {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var workers []runtimeAssistantWorker
	activePIDs := make(map[int]struct{})
	var deadConnClosed []runtimeAssistantWorker
	type connInfo struct {
		h      *runtimeConn
		pid    int
		procID osproc.ProcIdentity
	}
	var readyConns []connInfo
	for _, h := range b.conns {
		isClosedConn := h.superseded
		if !isClosedConn && h.peer != nil {
			select {
			case <-h.peer.Done():
				isClosedConn = true
			default:
			}
		}
		h.mu.Lock()
		if h.ready && h.hello.Caps.Assistant && h.pid > 0 {
			if !isClosedConn {
				readyConns = append(readyConns, connInfo{h: h, pid: h.pid, procID: h.procID})
			}
			attestedPIDs := make(map[int]struct{}, len(h.attestedPIDs)+len(h.assistantPIDs))
			for id, entry := range h.attestedPIDs {
				if entry.pid <= 0 {
					continue
				}
				if entry.procID.Start != "" && !entry.procID.StillIs(entry.pid) {
					continue
				}
				attestedPIDs[entry.pid] = struct{}{}
				if isClosedConn {
					if includeClosed {
						deadConnClosed = append(deadConnClosed, runtimeAssistantWorker{
							runtimePID: h.pid,
							pid:        entry.pid,
							procID:     entry.procID,
							session:    id,
							closed:     true,
						})
					}
					continue
				}
				activePIDs[entry.pid] = struct{}{}
				if includeActive {
					workers = append(workers, runtimeAssistantWorker{host: h, runtimePID: h.pid, pid: entry.pid, procID: entry.procID, session: id})
				}
			}
			for id, worker := range h.assistantPIDs {
				if worker <= 0 {
					continue
				}
				if _, taken := attestedPIDs[worker]; taken {
					continue
				}
				procID := h.assistantProcIDs[id]
				if procID.Start != "" && !procID.StillIs(worker) {
					continue
				}
				attestedPIDs[worker] = struct{}{}
				if isClosedConn {
					if includeClosed {
						deadConnClosed = append(deadConnClosed, runtimeAssistantWorker{
							runtimePID: h.pid,
							pid:        worker,
							procID:     procID,
							session:    id,
							closed:     true,
						})
					}
					continue
				}
				activePIDs[worker] = struct{}{}
				if includeActive {
					workers = append(workers, runtimeAssistantWorker{host: h, runtimePID: h.pid, pid: worker, procID: procID, session: id})
				}
			}
		}
		h.mu.Unlock()
	}
	if includeClosed {
		emittedClosed := make(map[int]struct{}, len(b.closedWorkers))
		for wpid, entry := range b.closedWorkers {
			if !closedWorkerAlive(wpid, entry, parent) {
				delete(b.closedWorkers, wpid)
				continue
			}
			if _, active := activePIDs[wpid]; active {
				continue
			}
			var host *runtimeConn
			for _, ci := range readyConns {
				if closedWorkerSameRuntime(entry, ci.pid, ci.procID) && (host == nil || ci.h.serial > host.serial) {
					host = ci.h
				}
			}
			emittedClosed[wpid] = struct{}{}
			workers = append(workers, runtimeAssistantWorker{
				host:       host,
				runtimePID: entry.runtimePID,
				pid:        wpid,
				procID:     entry.procID,
				session:    entry.session,
				closed:     true,
				revoked:    entry.revoked,
			})
		}
		for _, w := range deadConnClosed {
			if _, active := activePIDs[w.pid]; active {
				continue
			}
			if _, emitted := emittedClosed[w.pid]; emitted {
				continue
			}
			emittedClosed[w.pid] = struct{}{}
			workers = append(workers, w)
		}
	}
	return workers
}

func (b *runtimeRegistry) add(peer *rpc.Peer) *runtimeConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serial++
	h := &runtimeConn{serial: b.serial, peer: peer, acceptedAt: time.Now()}
	b.conns[h.serial] = h
	b.desktopMembershipRev++
	return h
}

func (b *runtimeRegistry) remove(h *runtimeConn) []string {
	id := h.id()
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	bumpDesktop := !h.ready || isAgyDesktopRuntimeHello(h.hello)
	h.mu.Unlock()
	delete(b.conns, h.serial)
	b.watches.Load().Left(h.serial)
	b.roStarts.Left(h.serial)
	if bumpDesktop {
		b.desktopMembershipRev++
	}
	for tok, rec := range b.originStarts {
		if rec.Host() == h {
			if rec.AttestedSession() == "" {
				rec.SetAborted(true)
			}
			delete(b.originStarts, tok)
		}
	}
	for tok, rec := range b.guestStarts {
		if rec.Host() == h {
			if rec.AttestedSession() == "" {
				rec.SetAborted(true)
			}
			delete(b.guestStarts, tok)
		}
	}
	b.drainConnWorkersLocked(h)
	var owned []string
	if !h.superseded {
		for sid, o := range b.owner {
			if o == h {
				owned = append(owned, sid)
			}
		}
	}
	b.leftUnlisted(id)
	b.leftRows(h, id)
	b.leftCodexClaims(id)
	b.agyWorkRemoveConnLocked(h, agyPresenceNow())
	b.recomputeOwners()
	if h.superseded {
		return nil
	}
	drop := map[string]struct{}{}
	for _, sid := range owned {
		if b.owner[sid] == nil {
			drop[sid] = struct{}{}
		}
	}
	if id != "" && b.byRuntime(id) == nil {
		for sid, k := range b.known {
			if k.runtime == id && b.owner[sid] == nil {
				drop[sid] = struct{}{}
			}
		}
	}
	if len(drop) == 0 {
		return nil
	}
	released := make([]string, 0, len(drop))
	for sid := range drop {
		released = append(released, sid)
	}
	return released
}

// recomputeOwners picks, for every listed session, the connection that answers for it. Two runtimes can list the
// same session: pi's web server lists sessions it can open from disk (status offline) while a pi in a terminal has
// one of them running. The one running it wins — a send must not reach a second writer of a file pi does not lock —
// and among equals the newest connection (a runtime that reconnected). Callers hold b.mu.
func (b *runtimeRegistry) recomputeOwners() {
	type claim struct {
		h    *runtimeConn
		live bool
	}
	best := map[string]claim{}
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		for _, s := range h.sessions {
			c := claim{h: h, live: s.Status != proto.StatusOffline}
			o, seen := best[s.SessionID]
			if !seen || c.live && !o.live || c.live == o.live && h.serial > o.h.serial {
				best[s.SessionID] = c
			}
		}
		h.mu.Unlock()
	}
	b.owner = make(map[string]*runtimeConn, len(best))
	for id, c := range best {
		b.owner[id] = c.h
	}
}

// setSessions is takeSessionList for a list whose rows are the caller's.
func (b *runtimeRegistry) setSessions(h *runtimeConn, list []proto.Session) (map[string]runtimereg.Attempt, []string) {
	return b.setSessionList(h, list, agyRowExtras{}, nil)
}

func (b *runtimeRegistry) setSessionList(h *runtimeConn, list []proto.Session, agy agyRowExtras, waits map[runtimeInputKey]runtimeInputReport) (map[string]runtimereg.Attempt, []string) {
	return b.takeSessionList(h, slices.Clone(list), agy, waits, b.watches.Load())
}

// takeSessionList transfers the rows to the registry. A publisher that keeps
// reading its snapshot after this call must supply an independent copy.
//
// It returns the session.watch request due for each session that book (of the hub connection the list is taken in for,
// watchesOf) watches and this connection was not asked for yet, and the sessions it now runs that another runtime
// started for the hub lately, which it has not been told of yet (runtime.driven).
func (b *runtimeRegistry) takeSessionList(h *runtimeConn, list []proto.Session, extras agyRowExtras, waits map[runtimeInputKey]runtimeInputReport, book *runtimereg.Watches) (map[string]runtimereg.Attempt, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return nil, nil
	}
	for i := range list {
		list[i].SetRestartGone(false) // runtimes never attest node restart-interrupted absence
	}
	b.recordProcessesLocked(h, list)
	h.mu.Lock()
	b.roStarts.Observe(h.serial, h.sessions, list)
	h.sessions = list
	h.sessionsGen.Add(1)
	if !h.sessionsListed {
		b.initialListGen++
		b.lastFirstListed = cmp.Or(h.hello.Name, h.hello.Runtime)
		if isAgyDesktopRuntimeHello(h.hello) {
			b.desktopMembershipRev++
		}
	}
	h.sessionsListed = true
	if len(h.closed) > 0 {
		keepClosed, staleClosed := runtimeextras.ClosedSessionsToKeep(list, h.closed)
		for _, id := range staleClosed {
			delete(h.stopCauses, id)
		}
		if len(keepClosed) == 0 {
			h.closed = nil
		} else {
			h.closed = keepClosed
		}
	}
	h.agyPaneBackground = extras.background
	h.agyNative = extras.native
	h.agyACPActive = extras.acpActive
	h.agyACPPIDs = extras.acpPIDs
	h.inputWaits = b.reconcileInputs(h, list, waits)
	if agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent) {
		h.agyPreviews = nextAgyPreviews(h.agyPreviews, list)
	}
	rt := h.hello.Runtime
	agent := cmp.Or(h.hello.Agent, rt)
	h.mu.Unlock()
	b.backAgain(rt) // its rows while it was away (runtimeaway.go): this list says what it has
	b.recomputeOwners()
	rewatch := map[string]runtimereg.Attempt{}
	var driven []string
	now := time.Now()
	h.mu.Lock()
	b.agyWorkObserveSessionsLocked(h, agent, list, agyPresenceNow())
	isRemoteConn := h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
	for _, s := range list {
		if isRemoteConn {
			b.markRemoteLocked(s.SessionID)
		}
		if b.owner[s.SessionID] != h {
			continue // another runtime has it running (recomputeOwners)
		}
		if runtimereg.StartedHere(s) {
			b.remember(h, s.SessionID, now)
		}
		if compact := b.compactions[s.SessionID]; compact != nil {
			if compact.runtime == h {
				compact.observe(s)
			} else if compact.silent && compact.state != nil &&
				(compact.state.State == proto.CompactionDone || compact.state.State == proto.CompactionFailed) &&
				!s.Compaction.Running() && !compact.postCompactWork {
				if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
					compact.postCompactWork = true
				} else if compact.awaitingFinalRow {
					// Settlement may precede the final export by several revisions. Capture it
					// on receipt, even if a later turn arrives before the list is read.
					compact.awaitingFinalRow = false
					if finished := compact.state.FinishedAt; finished != nil && !s.UpdatedAt.After(finished.Add(5*time.Second)) {
						compact.settledRev, compact.settledUpdatedAt = s.Rev, s.UpdatedAt
					}
				}
			}
		}
		if st, ok := b.started[s.SessionID]; ok && st.runtime != h.hello.Runtime && now.Sub(st.at) < drivenFor &&
			s.Status != proto.StatusOffline && !h.drivenTold[s.SessionID] {
			if h.drivenTold == nil {
				h.drivenTold = map[string]bool{}
			}
			h.drivenTold[s.SessionID] = true
			driven = append(driven, s.SessionID)
		}
		if attempt, due := book.Listed(h.serial, s.SessionID); due {
			rewatch[s.SessionID] = attempt
		}
	}
	h.mu.Unlock()
	return rewatch, driven
}

// beginReadonlyStart opens a window only when allow succeeds under the registry lock; allow must not re-enter it.
// Every start it opens is settled by finishReadonlyStart.
func (b *runtimeRegistry) beginReadonlyStart(h *runtimeConn, allow func() bool, predictedIDs ...string) (runtimebind.Start, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !allow() {
		return runtimebind.Start{}, false
	}
	return b.roStarts.BeginReadonly(h.serial, runtimeextras.OwnerIDSet(b.owner), predictedIDs...), true
}
func (b *runtimeRegistry) finishReadonlyStart(s runtimebind.Start, accepted bool, ids ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roStarts.Finish(s, accepted, ids...)
}

// beginPlainStart validates a plain start against pending windows and live state under one lock. expected is the id
// it was given ("": none), checkIDs the sessions it is about.
func (b *runtimeRegistry) beginPlainStart(h *runtimeConn, expected string, checkIDs []string, stateStillPlain func() bool) (runtimebind.Start, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.roStarts.Pending(checkIDs...) || !stateStillPlain() {
		return runtimebind.Start{}, false
	}
	return b.roStarts.BeginPlain(h.serial, expected), true
}
func (b *runtimeRegistry) isPendingReadonly(ids ...string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.roStarts.Pending(ids...)
}

// readonlySnapshot reads pending-window and persisted binding state under one registry lock so a late gate cannot mix
// pre-close binding with post-close pending state. Lock order is b.mu then the session-state lock in lookup.
func (b *runtimeRegistry) readonlySnapshot(ids []string, lookup func(...string) (string, bool, bool, string, bool)) (pending bool, rt string, persistedSandbox, dispatch bool, cwd string, conflict bool) {
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		pending = b.roStarts.Pending(ids...)
	}
	rt, persistedSandbox, dispatch, cwd, conflict = lookup(ids...)
	return
}

// assistantRuntimeByPrefix returns the newest ready assistant runtime matching id's session prefix.
func (b *runtimeRegistry) assistantRuntimeByPrefix(id string) (*runtimeConn, bool) {
	if b == nil || id == "" {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.hello.Caps.Assistant && runtimeSessionPrefixMatches(h.hello, id)
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	return best, best != nil
}

// unlistedAssistantRuntime reports a ready assistant runtime that has not yet pushed its first runtime.sessions list.
func (b *runtimeRegistry) unlistedAssistantRuntime() (string, bool) {
	return b.unlistedRuntime(func(hello *runtimeHello) bool { return hello.Caps.Assistant })
}

// incompleteSince reports whether a list whose runtime rows were copied under snap may be missing
// a connected runtime's first list: either a ready runtime was unlisted during the copy, one is
// ready and unlisted now, or a runtime completed its initial runtime.sessions delivery after the copy.
func (b *runtimeRegistry) incompleteSince(snap runtimeListSnapshot) (string, bool) {
	if snap.hasUnlisted {
		return snap.unlistedName, true
	}
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if snap.recorded && b.initialListGen != snap.initialListGen {
		return b.lastFirstListed, true
	}
	return b.unlistedRuntimeLocked(func(*runtimeHello) bool { return true })
}

func (b *runtimeRegistry) unlistedRuntime(matches func(*runtimeHello) bool) (string, bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unlistedRuntimeLocked(matches)
}

func (b *runtimeRegistry) unlistedRuntimeLocked(matches func(*runtimeHello) bool) (string, bool) {
	var first *runtimeConn
	var label string
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		pending := h.ready && !h.sessionsListed && matches(&h.hello)
		name := cmp.Or(h.hello.Name, h.hello.Runtime)
		h.mu.Unlock()
		if pending && (first == nil || h.serial < first.serial) {
			first, label = h, name
		}
	}
	return label, first != nil
}

func (b *runtimeRegistry) ownerOf(id string) *runtimeConn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.owner[id]
	if o == nil || o.superseded || b.conns[o.serial] != o {
		return nil
	}
	return o
}

type agyCompanionRow struct {
	native         bool
	acpActive      bool
	acpKnown       bool
	paneBackground []proto.BackgroundTask
}

// agyCompanionRows reports the local Antigravity companion's row provenance and activity as of its last list.
func (b *runtimeRegistry) agyCompanionRows() map[string]agyCompanionRow {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows map[string]agyCompanionRow
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.runsLocked().traits().localStore && h.daemon == "" {
			for _, s := range h.sessions {
				if b.owner[s.SessionID] != h {
					continue
				}
				if rows == nil {
					rows = make(map[string]agyCompanionRow, len(h.sessions))
				}
				active, known := h.agyACPActive[s.SessionID] // judged on native rows only (agyCompanionRowDriving)
				rows[s.SessionID] = agyCompanionRow{
					native:         h.agyNative[s.SessionID],
					acpActive:      active && h.agyNative[s.SessionID],
					acpKnown:       known && h.agyNative[s.SessionID],
					paneBackground: h.agyPaneBackground[s.SessionID],
				}
			}
		}
		h.mu.Unlock()
	}
	return rows
}

// agyNativeRows are the rows the Antigravity companion lists as conversations Persona neither started nor continued
// (agy_native, agyexited.go), from the connections each such row is listed by now; nil when there are none.
func (b *runtimeRegistry) agyNativeRows() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows map[string]bool
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.runsLocked().traits().localStore && h.daemon == "" {
			for id := range h.agyNative {
				if b.owner[id] != h {
					continue
				}
				if rows == nil {
					rows = make(map[string]bool, len(h.agyNative))
				}
				rows[id] = true
			}
		}
		h.mu.Unlock()
	}
	return rows
}

func (b *runtimeRegistry) connectionOrderLocked() []*runtimeConn {
	conns := make([]*runtimeConn, 0, len(b.conns))
	for _, conn := range b.conns {
		conns = append(conns, conn)
	}
	slices.SortFunc(conns, func(left, right *runtimeConn) int {
		return cmp.Compare(left.serial, right.serial)
	})
	return conns
}

// appendSessions appends every connected runtime's sessions to dst, each id once, in the order the runtimes connected:
// straight into the caller's list (sessionList's), not into a slice of their own grown row by row and copied again.
// Then the rows the runtimes that left are still listed with (runtimeaway.go). b.mu is held while each connection's
// rows are read under its h.mu, the order setSessions takes them in; nothing here calls out of the registry.
func (b *runtimeRegistry) appendSessions(dst []proto.Session) []proto.Session {
	rows, _ := b.appendSessionsWithState(dst)
	return rows
}

func (b *runtimeRegistry) appendSessionsWithState(dst []proto.Session) ([]proto.Session, runtimeListSnapshot) {
	if b == nil {
		return dst, runtimeListSnapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	snap := runtimeListSnapshot{initialListGen: b.initialListGen, recorded: true}
	for _, h := range b.connectionOrderLocked() {
		h.mu.Lock()
		if h.ready && !h.sessionsListed && !snap.hasUnlisted {
			snap.hasUnlisted = true
			snap.unlistedName = cmp.Or(h.hello.Name, h.hello.Runtime)
		}
		for i := range h.sessions {
			if b.owner[h.sessions[i].SessionID] == h {
				row := h.sessions[i]
				row.SetRestartGone(false) // runtimes never attest node restart-interrupted absence
				if compact := b.compactions[row.SessionID]; compact != nil {
					// The settlement notification can arrive before the list replaces its working row.
					// Keep the companion's classification of that row until it reports the next one.
					if compact.state.Running() || !row.Compaction.Running() {
						row.Compaction = compact.state
					}
					if compact.silent && compact.state != nil && !compact.postCompactWork {
						if row.Compaction.Running() {
							if row.Status == proto.StatusWorking && compact.prevStatus != "" {
								row.Status = compact.prevStatus
							}
						} else if row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked {
							compact.postCompactWork = true
						} else {
							withinGrace := compact.state.FinishedAt != nil && !row.UpdatedAt.After(compact.state.FinishedAt.Add(5*time.Second))
							sameRev := compact.settledRev == 0 || row.Rev <= compact.settledRev
							sameTime := !compact.settledUpdatedAt.IsZero() && !row.UpdatedAt.After(compact.settledUpdatedAt)
							compact.postCompactWork = !(sameRev && (sameTime || withinGrace) || withinGrace && row.Rev <= compact.settledRev+1)
						}
						if !compact.postCompactWork {
							row.LastText = compact.prevLastText
							if !compact.prevUpdatedAt.IsZero() {
								row.UpdatedAt = compact.prevUpdatedAt
							}
						}
					}
				}
				dst = append(dst, row)
			}
		}
		h.mu.Unlock()
	}
	// Then the rows of the runtimes that left within the retention window, which no connection lists.
	return runtimereg.AppendAway(dst, b.away, func(sid string) bool { return b.owner[sid] != nil }, time.Now(), runtimereg.UnlistedKeep), snap
}

func (b *runtimeRegistry) wasStarted(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.started[id]
	return ok
}

// rowsOfAgent are the rows the connected runtimes of agent own, each with its connection.
func (b *runtimeRegistry) rowsOfAgent(agent string) []agyRuntimeSnapshot {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []agyRuntimeSnapshot
	for _, h := range b.conns {
		if h.peer != nil {
			select {
			case <-h.peer.Done():
				continue
			default:
			}
		}
		h.mu.Lock()
		if h.ready && cmp.Or(h.hello.Agent, h.hello.Runtime) == agent {
			for i := range h.sessions {
				if b.owner[h.sessions[i].SessionID] == h {
					out = append(out, agyRuntimeSnapshot{host: h, row: h.sessions[i]})
				}
			}
		}
		h.mu.Unlock()
	}
	return out
}

func (b *runtimeRegistry) offerLocked(conn *runtimeConn, accepts func(*runtimeHello) bool) (string, bool) {
	conn.mu.Lock()
	id, offered := conn.hello.Runtime, conn.ready && accepts(&conn.hello)
	conn.mu.Unlock()
	return id, offered && (b.hostOff == nil || !b.hostOff(id))
}

// launcherOwners maps each launcher name the runtimes offer to the one connection that answers for it: the one
// connected first, so the form and session.start agree and do not change while both stay connected. The others'
// launcher of that name is not offered (logged once). A disabled engine runtime (b.hostOff) is left out before it can
// claim a name, so it never hides an enabled runtime's launcher of the same name. Callers hold b.mu.
func (b *runtimeRegistry) launcherOwners() map[string]*runtimeConn {
	owners := map[string]*runtimeConn{}
	ownerIDs := map[string]string{}
	for _, h := range b.connectionOrderLocked() {
		rt, ok := b.offerLocked(h, func(hello *runtimeHello) bool { return hello.Caps.Start })
		if !ok {
			continue
		}
		for _, l := range h.launcherList() {
			name := l.Name
			if owners[name] != nil {
				b.warnOnce(fmt.Sprintf("launcher %d %s", h.serial, name), "runtime %s #%d: launcher %q is offered by runtime %s already; not offered twice",
					rt, h.serial, name, ownerIDs[name])
				continue
			}
			owners[name], ownerIDs[name] = h, rt
		}
	}
	return owners
}

// piModelCatalog is the live Pi runtime that can answer for the `pi` launcher models query. Its agent/caps are enough
// to supply the directory; only launcherOwners (which requires caps.start) can claim session.start.
func (b *runtimeRegistry) piModelCatalog() *runtimeConn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.connectionOrderLocked() {
		if _, ok := b.offerLocked(h, func(hello *runtimeHello) bool { return hello.Agent == piAgent && hello.Caps.Models }); ok {
			return h
		}
	}
	return nil
}

// launchers are the runtimes' entries for the new-session form.
func (b *runtimeRegistry) launchers() []proto.Launcher {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Launcher
	for name, h := range b.launcherOwners() {
		l, _ := h.launcherNamed(name)
		h.mu.Lock()
		out = append(out, h.formLauncherLocked(l))
		h.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// formLauncherLocked is h's launcher l as the new-session form lists it. Agent, as for a Codex launcher
// (proto.Launcher.Agent): what it starts is not Claude Code, so the apps do not offer it where only Claude Code or
// Codex can run (the Persona assistant). The permission modes it lists only then: Claude Code's are the apps' own
// five (#8261). Callers hold h.mu.
func (h *runtimeConn) formLauncherLocked(l runtimeLauncher) proto.Launcher {
	agent := cmp.Or(l.Agent, h.hello.Agent, h.hello.Runtime)
	modes := l.PermissionModes
	if agent == "claude" {
		agent, modes = "", 0
	}
	assistant := h.hello.Caps.Assistant && l.Name == h.hello.Launcher
	assistantFor := ""
	if assistant && l.AssistantFor != l.Name { // only the launcher that runs the assistant says what it runs it for
		assistantFor = l.AssistantFor
	}
	own := agent == h.hello.Runtime // not another agent's launcher the companion also offers
	builtinCompanion := h.builtinCompanionLocked() && own
	// model.run answers for it with the node's own agy: the built-in companion's, or an external one's on the node's own
	// agy sign-in (RuntimeHost.localAgyAccount, #28936).
	modelRun := builtinCompanion || h.localAgy && own
	inboxPolicy := builtinCompanion && assistant && h.inboxPolicyLocked()
	guestIsolation := builtinCompanion && assistant && h.guestIsolationLocked()
	enforceReadonly := h.supportsEnforcedReadonlyLockedForLauncher(l.Name)
	return proto.Launcher{Name: l.Name, Model: l.Model, Source: h.hello.Runtime, Agent: agent, QuotaScope: proto.RuntimeQuotaScope(h.hello.Runtime, l.Name), PromptOptional: l.PromptOptional, Assistant: assistant, SupervisionPolicy: assistant && h.hello.Caps.SupervisionPolicy, InboxPolicy: inboxPolicy, GuestIsolation: guestIsolation, EnforceReadonly: enforceReadonly, AssistantFor: assistantFor, AutoAccept: l.AutoAccept, DisplayName: l.DisplayName, PermissionModes: modes, BuiltinCompanion: builtinCompanion, ModelRun: modelRun}
}

// launcherRuntime is the runtime offering a launcher name, nil when none does.
func (b *runtimeRegistry) launcherRuntime(name string) *runtimeConn {
	if b == nil || name == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.launcherOwners()[name]
}

// sessionInPane is the session a runtime runs in the terminal pane (its list's pane_id, as own writes it: node ownPane
// takes the node's own herdr session off), "" when none says so. Only sessions it lists as running: a pane outlives
// the pi that told it.
func (b *runtimeRegistry) sessionInPane(pane string, own func(string) string) string {
	if b == nil || pane == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		for _, s := range h.sessions {
			// The hint as the node writes panes, or bare as an extension that does not name the session sends it.
			if p := h.panes[s.SessionID]; p != "" && (p == pane || own(p) == pane) && s.Status != proto.StatusOffline {
				h.mu.Unlock()
				return s.SessionID
			}
		}
		h.mu.Unlock()
	}
	return ""
}

// markClosed records that session.close succeeded on h for id, immediately evicting any stale listed row from h
// without forgetting b.known[id] (so history reads still route to h) while waiting for the runtime's next snapshot.
func (b *runtimeRegistry) markClosed(h *runtimeConn, id string) {
	b.markClosedAtGen(h, id, 0, false)
}

func (b *runtimeRegistry) mutateConnAtGen(h *runtimeConn, expectGen uint64, checkGen, recompute bool, fn func() bool) bool {
	if b == nil || h == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if h.serial > 0 && (b.conns[h.serial] != h || h.superseded) {
		return false
	}
	h.mu.Lock()
	if checkGen && h.profileGen != expectGen {
		h.mu.Unlock()
		return false
	}
	ok := fn()
	h.mu.Unlock()
	if ok && recompute {
		b.recomputeOwners()
	}
	return ok
}

func (b *runtimeRegistry) markArchivedAtGen(h *runtimeConn, id string, expectGen uint64, checkGen bool) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, true, func() bool {
		h.sessions = slices.DeleteFunc(slices.Clone(h.sessions), func(s proto.Session) bool { return s.SessionID == id })
		if h.closeGen == nil {
			h.closeGen = map[string]uint64{}
		}
		h.closeGen[id]++
		return true
	})
}

func (b *runtimeRegistry) purgeReplacedDesktop(h *runtimeConn) []string {
	if b == nil || h == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h.superseded = true
	b.drainConnWorkersLocked(h)
	h.mu.Lock()
	rt := h.hello.Runtime
	h.mu.Unlock()
	drop := map[string]struct{}{}
	for sid, owner := range b.owner {
		if owner == h {
			drop[sid] = struct{}{}
		}
	}
	for sid, k := range b.known {
		if k.runtime == rt && (b.owner[sid] == nil || b.owner[sid] == h) {
			drop[sid] = struct{}{}
			delete(b.known, sid)
		}
	}
	b.desktopMembershipRev++
	b.recomputeOwners()
	if len(drop) == 0 {
		return nil
	}
	out := make([]string, 0, len(drop))
	for sid := range drop {
		out = append(out, sid)
	}
	return out
}

func (b *runtimeRegistry) markClosedAtGen(h *runtimeConn, id string, expectGen uint64, checkGen bool) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, true, func() bool {
		h.sessions = slices.DeleteFunc(slices.Clone(h.sessions), func(s proto.Session) bool { return s.SessionID == id })
		if h.closed == nil {
			h.closed = map[string]bool{}
		}
		if h.closeGen == nil {
			h.closeGen = map[string]uint64{}
		}
		h.closed[id] = true
		h.closeGen[id]++
		if c := b.compactions[id]; c != nil && c.runtime == h && c.generation != "" {
			c.settle("the session closed during compaction")
		}
		return true
	})
}

func (b *runtimeRegistry) setSessionManualTitleAtGen(h *runtimeConn, id string, expectGen uint64, checkGen bool, title string) bool {
	if id == "" || title == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, false, func() bool {
		h.sessions = runtimeextras.SetRowManualTitle(h.sessions, id, title)
		return true
	})
}

func (b *runtimeRegistry) setStopCauseAtGen(h *runtimeConn, id string, expectGen uint64, checkGen bool, cause proto.StopCause) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, false, func() bool {
		if h.stopCauses == nil {
			h.stopCauses = map[string]proto.StopCause{}
		}
		h.stopCauses[id] = cause
		return true
	})
}

func (h *runtimeConn) closeGenOf(id string) uint64 {
	if h == nil || id == "" {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeGen[id]
}

func (h *runtimeConn) closedOnGen(id string, expectGen uint64) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileGen == expectGen && h.closed[id]
}

func (h *runtimeConn) hasRowOrClosed(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed[id] {
		return true
	}
	_, ok := h.rowLocked(id)
	return ok
}

func (h *runtimeConn) currentProfileGen() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileGen
}

func (h *runtimeConn) hasLiveRow(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	row, ok := h.rowLocked(id)
	h.mu.Unlock()
	return ok && row.Status != proto.StatusOffline
}

func (b *runtimeRegistry) clearCloseStateAtGen(h *runtimeConn, id string, expectGen uint64, checkGen bool, expectCloseGen ...uint64) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, false, func() bool {
		if len(expectCloseGen) > 0 && h.closeGen[id] != expectCloseGen[0] {
			return false
		}
		delete(h.stopCauses, id)
		delete(h.closed, id)
		return true
	})
}

// setSessionManualTitle updates h's cached row title immediately after session.rename succeeds.
func (h *runtimeConn) setSessionManualTitle(id, title string) {
	if h == nil || id == "" || title == "" {
		return
	}
	h.mu.Lock()
	h.sessions = runtimeextras.SetRowManualTitle(h.sessions, id, title)
	h.mu.Unlock()
}

func (h *runtimeConn) clearSessionQueueIfUnchanged(id string, gen uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessionsGen.Load() == gen {
		h.sessions, _ = runtimeextras.ClearRowQueue(h.sessions, id)
	}
}

// agyPaneRenameConn returns the local, non-daemon, non-remote Antigravity companion that can rename conversation's
// title in rootDir (with defaultRoot as the node's default agy data dir), if connected and rename-capable.
func (b *runtimeRegistry) agyPaneRenameConn(conversation, rootDir, defaultRoot string) *runtimeConn {
	if b == nil || conversation == "" {
		return nil
	}
	rootMatches := func(h *runtimeConn) bool {
		if dir := h.hello.DataDir; dir != "" {
			return sameDir(dir, rootDir)
		}
		return h.runsLocked().traits().localStore && (rootDir == "" || sameDir(rootDir, defaultRoot))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *runtimeConn
	var bestOwns bool
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		local := h.ready && agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent) && rootMatches(h)
		canRename := local && h.hello.Caps.Rename
		owns := local && (b.owner[agyAgent+"-"+conversation] == h || b.owner[h.hello.Runtime+"-"+conversation] == h)
		h.mu.Unlock()
		if owns && !canRename {
			return nil
		}
		if canRename && (best == nil || (owns && !bestOwns) || (owns == bestOwns && h.serial > best.serial)) {
			best, bestOwns = h, owns
		}
	}
	return best
}

// rowOf is the row of the runtime that answers for session id (ownerOf), with that runtime.
func (b *runtimeRegistry) rowOf(id string) (proto.Session, *runtimeConn, bool) {
	s, h, _, ok := b.rowOfGen(id)
	return s, h, ok
}

func (b *runtimeRegistry) rowOfGen(id string) (proto.Session, *runtimeConn, uint64, bool) {
	if b == nil || id == "" {
		return proto.Session{}, nil, 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if h == nil || h.superseded || (h.serial > 0 && b.conns[h.serial] != h) {
		return proto.Session{}, nil, 0, false
	}
	h.mu.Lock()
	s, ok := h.rowLocked(id)
	gen := h.profileGen
	h.mu.Unlock()
	return s, h, gen, ok
}

const (
	agyRemoteRuntimeID = "agy-remote"
	agyRemotePrefix    = "agyr-"
)

// runtimeSessionPrefixMatches reports whether session id belongs to runtime hello's session ID namespace.
func runtimeSessionPrefixMatches(hello runtimeHello, id string) bool {
	return runtimeextras.RuntimeSessionPrefixMatches(hello.Runtime, hello.Agent, id, agyRemoteRuntimeID, agyRemotePrefix)
}

func (h *runtimeConn) ownsSessionPrefix(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	hello := h.hello
	h.mu.Unlock()
	return runtimeSessionPrefixMatches(hello, id)
}

// unlistedRuntimeByPrefix reports a ready runtime matching id's session prefix that has not pushed its first
// runtime.sessions list yet.
func (b *runtimeRegistry) unlistedRuntimeByPrefix(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	return b.unlistedRuntime(func(hello *runtimeHello) bool { return runtimeSessionPrefixMatches(*hello, id) })
}

const runtimePreHelloGrace = 10 * time.Second

func (b *runtimeRegistry) hasPreHelloConn() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hasPreHelloConnLocked(time.Now())
}

func (b *runtimeRegistry) hasPreHelloConnLocked(now time.Time) bool {
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		pending := !h.ready && h.daemon == "" && !h.acceptedAt.IsZero() && now.Sub(h.acceptedAt) < runtimePreHelloGrace
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

// desktopOwnersOf returns all ready local Antigravity Desktop companions currently listing id.
func (b *runtimeRegistry) desktopOwnersOf(id string) []*runtimeConn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.desktopOwnersOfLocked(id)
}

func (b *runtimeRegistry) desktopOwnersOfLocked(id string) []*runtimeConn {
	var out []*runtimeConn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		match := h.ready && h.daemon == "" && isAgyDesktopRuntimeHello(h.hello)
		if match {
			_, match = h.rowLocked(id)
		}
		h.mu.Unlock()
		if match {
			out = append(out, h)
		}
	}
	return out
}

// unlistedDesktopByPrefix reports a ready Desktop companion matching id's prefix that has not pushed its first list yet.
func (b *runtimeRegistry) unlistedDesktopByPrefix(id string) (runtimeID string, supportsProbe bool, ok bool) {
	if b == nil || id == "" {
		return "", false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unlistedDesktopByPrefixLocked(id)
}

func (b *runtimeRegistry) unlistedDesktopByPrefixLocked(id string) (runtimeID string, supportsProbe bool, ok bool) {
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		match := h.ready && !h.sessionsListed && h.daemon == "" && isAgyDesktopRuntimeHello(h.hello) && runtimeSessionPrefixMatches(h.hello, id)
		rtID, probe := h.hello.Runtime, h.hello.Caps.VerifySession && h.hello.Caps.ProbeOwner
		h.mu.Unlock()
		if match {
			return rtID, probe, true
		}
	}
	return "", false, false
}

func (b *runtimeRegistry) listedDesktopPeersByPrefixLocked(id string) []runtimePeerGen {
	var out []runtimePeerGen
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.sessionsListed && h.daemon == "" && isAgyDesktopRuntimeHello(h.hello) && runtimeSessionPrefixMatches(h.hello, id)
		gen := h.profileGen
		h.mu.Unlock()
		if ok {
			out = append(out, runtimePeerGen{c: h, gen: gen})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].c.serial < out[j].c.serial })
	return out
}

func (b *runtimeRegistry) desktopPeerSummary(id string) (hasPreHello, unlistedSingle, multiDesktop bool, unlistedLabel string) {
	if b == nil || id == "" {
		return false, false, false, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hasPreHello = b.hasPreHelloConnLocked(time.Now())
	total := 0
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		match := h.ready && h.daemon == "" && isAgyDesktopRuntimeHello(h.hello) && runtimeSessionPrefixMatches(h.hello, id)
		unlisted, label := match && !h.sessionsListed, cmp.Or(h.hello.Name, h.hello.Runtime)
		h.mu.Unlock()
		if match {
			total++
			if unlisted {
				unlistedSingle, unlistedLabel = true, label
			}
		}
	}
	return hasPreHello, total == 1 && unlistedSingle, total > 1, unlistedLabel
}

func (b *runtimeRegistry) desktopProbeSnapshot(id string) (peers []runtimePeerGen, memRev uint64, awayLabel string, ok bool) {
	if b == nil || id == "" {
		return nil, 0, "", true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hasPreHelloConnLocked(time.Now()) {
		return nil, 0, agyDesktopRuntimeID, false
	}
	if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
		return nil, 0, rt, false
	}
	return b.listedDesktopPeersByPrefixLocked(id), b.desktopMembershipRev, "", true
}

func (b *runtimeRegistry) validateDesktopProbeSet(id string, peers []runtimePeerGen, winner *runtimeConn, winnerGen uint64, requireNoOwners, rememberWinner bool) (uint64, error) {
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hasPreHelloConnLocked(time.Now()) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
		return 0, b.awayErr(rt)
	}
	cur := b.listedDesktopPeersByPrefixLocked(id)
	if len(cur) != len(peers) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	for i, p := range peers {
		if cur[i] != p {
			return 0, b.awayErr(p.c.label())
		}
		if _, _, err := b.checkPeerGenLocked(p.c, true, p.gen, true); err != nil {
			return 0, err
		}
	}
	if requireNoOwners && (len(b.desktopOwnersOfLocked(id)) > 0 || b.owner[id] != nil) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	if winner != nil {
		if _, err := b.checkDispatchCtxLocked(winner, id, true, runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDispatchCtx(context.Background(), winnerGen, false))); err != nil {
			return 0, err
		}
		if rememberWinner && b.owner[id] == nil {
			winner.mu.Lock()
			b.remember(winner, id, time.Now())
			winner.mu.Unlock()
		}
	}
	return b.desktopMembershipRev, nil
}

// invalidateDataDir updates h's resolved data directory, bumps its profile generation, and atomically clears prior
// profile inventory and ownership when the directory changed after listing sessions.
func (b *runtimeRegistry) invalidateDataDir(h *runtimeConn, cleanDir string) bool {
	if b == nil || h == nil || cleanDir == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns[h.serial] != h || h.superseded {
		return false
	}
	h.mu.Lock()
	if !h.ready || h.daemon != "" || h.hello.DataDir == cleanDir {
		h.mu.Unlock()
		return false
	}
	prevDir := h.hello.DataDir
	h.hello.DataDir = cleanDir
	h.profileGen++
	wasListed := h.sessionsListed || len(h.sessions) > 0
	isDesktop := isAgyDesktopRuntimeHello(h.hello)
	rt := h.hello.Runtime
	if wasListed {
		h.sessions, h.sessionsListed, h.closed, h.closeGen, h.stopCauses, h.panes, h.resume = nil, false, nil, nil, nil, nil, nil
		h.transcripts, h.earlier, h.held, h.codexThreads, h.agyConversations, h.agyPaneBackground = nil, nil, nil, nil, nil, nil
		h.agyNative, h.agyACPActive, h.agyACPPIDs, h.agyPreviews, h.inputWaits, h.pendingPlanModes = nil, nil, nil, nil, nil, nil
	}
	h.mu.Unlock()
	if b.lastDataDir == nil {
		b.lastDataDir = map[string]string{}
	}
	b.lastDataDir[rt] = cleanDir
	if !wasListed && prevDir == "" {
		return false
	}
	if isDesktop {
		b.desktopMembershipRev++
		for sid := range b.unclaimed {
			if isAgyDesktopSessionID(sid) {
				delete(b.unclaimed, sid)
			}
		}
	}
	b.recomputeOwners()
	if isDesktop || prevDir != "" {
		for sid, k := range b.known {
			if k.runtime == rt && (b.owner[sid] == nil || k.connSerial == h.serial) {
				delete(b.known, sid)
			}
		}
	}
	return true
}

func (b *runtimeRegistry) ownerConnGen(id string) (*runtimeConn, uint64, bool) {
	if b == nil || id == "" {
		return nil, 0, false
	}
	if parent, _, split := splitRuntimeChild(id); split {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if h == nil || h.superseded || b.conns[h.serial] != h {
		return nil, 0, false
	}
	h.mu.Lock()
	gen := h.profileGen
	h.mu.Unlock()
	return h, gen, true
}

func (b *runtimeRegistry) ownerScope(id string) (serial int, gen uint64, ok bool) {
	h, gen, ok := b.ownerConnGen(id)
	if !ok {
		return 0, 0, false
	}
	return h.serial, gen, true
}

func (b *runtimeRegistry) ownsGen(h *runtimeConn, id string) (uint64, bool) {
	if b == nil || h == nil || id == "" {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownsGenLocked(h, id)
}

func (b *runtimeRegistry) ownsGenLocked(h *runtimeConn, id string) (uint64, bool) {
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	if b.conns[h.serial] != h || h.superseded {
		return 0, false
	}
	h.mu.Lock()
	rt, gen, closed := h.hello.Runtime, h.profileGen, h.closed[id]
	h.mu.Unlock()
	if closed {
		return 0, false
	}
	if o := b.owner[id]; o != nil {
		if o != h {
			return 0, false
		}
	} else if k := b.known[id]; k.runtime != rt || (isAgyDesktopSessionID(id) && k.connSerial > 0 && (k.connSerial != h.serial || k.profileGen != gen)) {
		return 0, false
	}
	if isAgyDesktopSessionID(id) {
		if owners := b.desktopOwnersOfLocked(id); len(owners) > 1 || (len(owners) == 1 && owners[0] != h) {
			return 0, false
		}
	}
	return gen, true
}

func (b *runtimeRegistry) ownsAtGen(h *runtimeConn, id string, expectGen uint64) bool {
	gen, ok := b.ownsGen(h, id)
	return ok && gen == expectGen
}

func (b *runtimeRegistry) checkPeerGenLocked(h *runtimeConn, isDesktop bool, expectGen uint64, checkGen bool) (uint64, string, error) {
	h.mu.Lock()
	ready, listed, gen, rtLabel := h.ready, h.sessionsListed, h.profileGen, cmp.Or(h.hello.Name, h.hello.Runtime)
	h.mu.Unlock()
	if h.peer != nil {
		select {
		case <-h.peer.Done():
			return 0, rtLabel, b.awayErr(rtLabel)
		default:
		}
	}
	if h.superseded || (h.serial > 0 && (b.conns[h.serial] != h || !ready || (checkGen && gen != expectGen) || (isDesktop && !listed))) {
		return 0, rtLabel, b.awayErr(rtLabel)
	}
	return gen, rtLabel, nil
}

// checkPeerGen verifies under b.mu -> h.mu that h is a live, non-superseded member at expectGen.
func (b *runtimeRegistry) checkPeerGen(h *runtimeConn, isDesktop bool, expectGen uint64, checkGen bool) (uint64, error) {
	if h == nil {
		return 0, b.awayErr("")
	}
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	gen, _, err := b.checkPeerGenLocked(h, isDesktop, expectGen, checkGen)
	return gen, err
}

// ownsLiveAtGen atomically verifies h is live, non-superseded, at expectGen, and uniquely owns live session id
// (enforcing full ownsLive closed/archived/deleted/disconnected checks plus unique Desktop ownership).
func (b *runtimeRegistry) ownsLiveAtGen(h *runtimeConn, id string, expectGen uint64) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	if parent, _, ok := splitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	isDesktop := isAgyDesktopSessionID(id)
	if _, err := b.checkDispatchCtxLocked(h, id, isDesktop, runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDispatchCtx(context.Background(), expectGen, true))); err != nil {
		return false
	}
	h.mu.Lock()
	row, ok := h.rowLocked(id)
	closed := h.closed[id]
	h.mu.Unlock()
	return ok && !closed && runtimereg.LiveSessionRow(row) && (!isDesktop || b.owner[id] == h)
}

func (b *runtimeRegistry) checkDispatch(h *runtimeConn, id string, isDesktop bool, expectGen uint64, checkGen, leased bool) (uint64, error) {
	d := runtimeextras.RuntimeDispatchCtx{}
	if checkGen || leased {
		d = runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDispatchCtx(context.Background(), expectGen, leased))
	}
	if !checkGen {
		return b.checkDispatchSimple(h, id, isDesktop, leased)
	}
	return b.checkDispatchCtx(h, id, isDesktop, d)
}

func (b *runtimeRegistry) checkDispatchSimple(h *runtimeConn, id string, isDesktop, leased bool) (uint64, error) {
	if h == nil {
		return 0, b.awayErr("")
	}
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkDispatchLocked(h, id, isDesktop, 0, false, leased, false, false, nil, 0, false)
}

func (b *runtimeRegistry) checkDispatchCtx(h *runtimeConn, id string, isDesktop bool, d runtimeextras.RuntimeDispatchCtx) (uint64, error) {
	if h == nil {
		return 0, b.awayErr("")
	}
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkDispatchCtxLocked(h, id, isDesktop, d)
}

func (b *runtimeRegistry) checkDispatchCtxLocked(h *runtimeConn, id string, isDesktop bool, d runtimeextras.RuntimeDispatchCtx) (uint64, error) {
	from, _ := d.HandoverFrom().(*runtimeConn)
	return b.checkDispatchLocked(h, id, isDesktop, d.Gen(), d.HasGen(), d.Leased(), d.LiveHandover(), d.Handover(), from, d.DesktopRev(), d.HasDesktopRev())
}

func (b *runtimeRegistry) checkDispatchLocked(h *runtimeConn, id string, isDesktop bool, expectGen uint64, checkGen, leased, liveHandover, handover bool, handoverFrom *runtimeConn, desktopRev uint64, hasDesktopRev bool) (uint64, error) {
	gen, rtLabel, err := b.checkPeerGenLocked(h, isDesktop, expectGen, checkGen)
	if err != nil || id == "" {
		return gen, err
	}
	listedOnH, liveOnH, closedOnH := false, false, false
	if leased || liveHandover || handover {
		h.mu.Lock()
		row, ok := h.rowLocked(id)
		closedOnH = h.closed[id]
		h.mu.Unlock()
		listedOnH = ok
		liveOnH = ok && !closedOnH && runtimereg.LiveSessionRow(row)
	}
	if handover && !liveHandover && (closedOnH || (listedOnH && !liveOnH)) {
		return 0, b.awayErr(rtLabel)
	}
	if !isDesktop {
		if liveHandover && (!liveOnH || b.owner[id] != h) {
			return 0, b.awayErr(rtLabel)
		}
		ownerMismatch := b.owner[id] != nil && b.owner[id] != h && (!handover || handoverFrom == nil || b.owner[id] != handoverFrom)
		if (leased && !liveOnH) || (!leased && ownerMismatch) {
			return 0, b.awayErr(rtLabel)
		}
		return gen, nil
	}
	owners := b.desktopOwnersOfLocked(id)
	if handover && handoverFrom != nil {
		owners = slices.DeleteFunc(owners, func(c *runtimeConn) bool { return c == handoverFrom })
	}
	ownerMismatch := b.owner[id] != nil && b.owner[id] != h && (!handover || handoverFrom == nil || b.owner[id] != handoverFrom)
	if len(owners) > 1 || (len(owners) == 1 && owners[0] != h) || ownerMismatch {
		return 0, refusal("runtime_ambiguous", "multiple Antigravity Desktop companions match session "+id, nil)
	}
	if (leased || liveHandover) && (!liveOnH || (liveHandover && b.owner[id] != h)) {
		return 0, b.awayErr(rtLabel)
	}
	if hasDesktopRev {
		if b.desktopMembershipRev != desktopRev || b.hasPreHelloConnLocked(time.Now()) {
			return 0, b.awayErr(agyDesktopRuntimeID)
		}
		if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
			return 0, b.awayErr(rt)
		}
	}
	return gen, nil
}

// hasListedRuntimePrefix reports whether any ready connected runtime matching id's session prefix has already
// pushed its initial runtime.sessions list.
func (b *runtimeRegistry) hasListedRuntimePrefix(id string) bool {
	return len(b.listedByPrefix(id)) > 0
}

// listedByPrefix returns ready connected runtimes matching id's session prefix that have already pushed their
// initial runtime.sessions list.
func (b *runtimeRegistry) listedByPrefix(id string) []*runtimeConn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*runtimeConn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		listed := h.ready && h.sessionsListed && runtimeSessionPrefixMatches(h.hello, id)
		h.mu.Unlock()
		if listed {
			out = append(out, h)
		}
	}
	return out
}
