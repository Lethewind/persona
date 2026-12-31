package node

import (
	"log"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// A resident node keeps headless conversations across a hub restart/reconnect (docs/operations/hub-restart.md "Chats
// not interrupted: hosting by the resident node"): the Node serving the connection changes (attach.go) but the assistant
// processes, turns, tasks and monitors go on, and the next Node takes them over so new output reaches the hub. Without
// a resident node (`node --stdio` serving the hub itself) the processes end with the connection: Serve returns only
// after reapAssistants stops and stops them (stopAndWait), else they would run beside the next node's processes (#4259).

// AssistantsBusy reports live turns, compactions and background work.
func AssistantsBusy() bool {
	var busy bool
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		turn, compacting, _, tasks := p.Activity()
		busy = p.Alive() && (turn || compacting || tasks > 0)
		return !busy
	})
	return busy
}

// keeperStopGrace is how long stopAndWait gives conversations to end on SIGTERM before it kills their process
// groups; keeperKillWait bounds the wait after that SIGKILL. Variables so tests can doctor.Shorten them.
var (
	keeperStopGrace = 5 * time.Second
	keeperKillWait  = 2 * time.Second
)

// stopAndWait stops procs within the resident node's bounds and returns how many still run after SIGKILL.
func stopAndWait(procs []*nodeassistant.Process) int {
	return nodeassistant.StopAndWait(procs, keeperStopGrace, keeperKillWait)
}

// residentShare is what the connections of a resident node use together: the conversations they hand on, their recovery
// chains, the warm cache connections and the gate proxy whose addresses the kept processes hold.
type residentShare struct {
	kept       *nodeassistant.Resident
	recoveries *nodeassistant.Recoveries
	warm       *nodeassistant.WarmPool
	// gates is the process's gate proxy: the conversations kept hold their addresses at it (Node.gateOwner).
	gates larkgate.Gates
	// reviews is the connection a Codex review that outlived its own is asked on.
	reviews sessionexec.LoadedConnection[reviewSeat]
}

func newResidentShare() *residentShare {
	recoveries, warm := nodeassistant.NewRecoveries(), nodeassistant.NewWarmPool()
	return &residentShare{kept: nodeassistant.NewResident(recoveries, warm), recoveries: recoveries, warm: warm}
}

// joins has n be one of its connections, before n serves.
func (r *residentShare) joins(n *Node) {
	n.handsOn, n.sharedGates, n.assistantState.recoveries, n.assistantState.cacheWarm, n.reviews = r.kept, &r.gates, r.recoveries, r.warm, &r.reviews
}

// end ends what is kept, after the last connection handed it over.
func (r *residentShare) end() {
	if left := r.kept.End(residentEnd{}, keeperStopGrace, keeperKillWait); left > 0 {
		log.Printf("node: %d kept conversations still running after SIGKILL", left)
	}
	if armed, _, _ := runnerHandoverArmed(); !armed {
		if sources := r.gates.Existing().Sources(); sources != nil {
			sources.Close()
		}
	}
}

// seat is n's place among the connections of its node process.
func (n *Node) seat() nodeassistant.Seat {
	return nodeassistant.NewSeat(n.handsOn, n, &n.processes, &n.policy)
}

func (n *Node) publishSession(p *nodeassistant.Process) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.seat().Publish(p)
}

// takeOverAssistants has n go on with the conversations of the connection before it.
func (n *Node) takeOverAssistants() (taken []*nodeassistant.Process) {
	n.mu.Lock()
	defer n.mu.Unlock()
	taken, n.carriedFailures = n.seat().TakeOver()
	return taken
}

// resumeAdoptedFailures continues the failures a take-over brought once session state has loaded (startState): an earlier send
// would read empty state and write it back (#3495). Without state, or when a failure cannot continue, publish it final.
func (n *Node) resumeAdoptedFailures(loaded bool) {
	n.mu.Lock()
	carried, recoveries := n.carriedFailures, n.recoveries()
	n.carriedFailures = nil
	n.mu.Unlock()
	for _, c := range carried {
		p, chain, text, kinds := c.Resume()
		if !loaded || !n.recoverAssistantResultFor(p, chain, true, text, kinds...) {
			n.finishAssistantRecovery(p, chain, func(on *nodeassistant.Process) (nodeassistant.ChainEnd, bool) {
				return recoveries.End(p.ID(), chain, on)
			})
		}
	}
}

// ownerOf is the Node p is on, n before it has one.
func ownerOf(p *nodeassistant.Process, n *Node) *Node {
	if o, _ := p.Connection().(*Node); o != nil {
		return o
	}
	return n
}

// AssistantLog is where a process on n says what went wrong.
func (n *Node) AssistantLog(format string, args ...any) { n.logf(format, args...) }

// resumeAssistants: the new-connection Node took kept conversations over. Their state goes to the hub (nothing told
// was lost; this Node starts from the hub's), and in-flight text is sent again so a reconnecting app sees the answer continue.
func (n *Node) resumeAssistants(adopted []*nodeassistant.Process) {
	n.persistAdoptedTasks(adopted)
	for _, p := range adopted {
		n.deltaOrder.Lock()
		if text := p.UnfinishedText(); text != "" {
			n.notifyLive(p, text)
		}
		n.deltaOrder.Unlock()
		if p.Codex() != nil {
			scheduleTaskSync(p, false)
		}
	}
	if len(adopted) > 0 {
		n.logger.Printf("took over %d running conversations from the last hub connection", len(adopted))
		n.notifySessions()
	}
}

// persistAdoptedTasks writes what each process learned before n had its record: in the handover, or before n's state loaded.
func (n *Node) persistAdoptedTasks(adopted []*nodeassistant.Process) {
	for _, p := range adopted {
		n.commitAssistantTasks(p, nodeassistant.TasksTakenOver(n))
	}
}

// takeStoppedTasks are the conversations stopped while no record of theirs was at hand. Nothing is taken once n handed its
// conversations over: the next connection reads it.
func (n *Node) takeStoppedTasks() (stopped []recordwire.AssistantLaunch) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.assistantState.recoveryClosed {
		return nil
	}
	for id, p := range n.seat().TakeStopped() {
		stopped = append(stopped, launchOf(p, id))
	}
	return stopped
}

// handOverAssistants leaves this Node's conversations to the next connection (Serve's end, before the next one
// starts: attach.go waits for it) and stops what cannot be kept.
func (n *Node) handOverAssistants() {
	n.execution().Held().Wait() // the next connection would find the one being sent in the state still
	n.mu.Lock()
	n.assistantState.recoveryClosed = true
	// The table was published empty at AttachWithTransport before handoff, so gap failures write this same table (#33387).
	recoveries := n.recoveries()
	standing := recoveries.Standing() // under the same lock: a Stop from now on ends the chain, and waits for the send all the same
	n.mu.Unlock()
	if assistantRecoveryGapGate != nil {
		assistantRecoveryGapGate()
	} // test seam: a Stop comes here
	for id := range standing {
		for done, _ := recoveries.Sending(id); done != nil; done, _ = recoveries.Sending(id) {
			<-done // the active send has delivered or the chain has published its final state; no old sender remains
		}
		// Also serialize with any ordinary in-flight send before the process changes owner.
		unlock := n.execution().Writes().Take(id)
		unlock()
	}
	n.mu.Lock()
	stop := n.seat().HandOver()
	n.mu.Unlock()
	for _, p := range stop {
		p.Stop()
	}
}
