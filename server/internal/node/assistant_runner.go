package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// A launch slot (nodeassistant.Runner.Claim) is the single per-conversation launch gate: it holds the active runner per
// conversation id and makes every stop/reap/retire path wait for the previous runner to retire before a replacement
// spawns. Reclaim never touches a slot whose runner this process owns.

// runnerPathsFit refuses a launch none of whose directories can hold conv's runner socket names
// (noderunner.CheckSocketPaths), in words the user can act on: the data folder's path is too long. It runs before
// anything binds a name, the gate socket included; that bind would only fail with "invalid argument".
func runnerPathsFit(dataDir, conv string) error {
	err := noderunner.CheckSocketPaths(dataDir, conv)
	if errors.Is(err, noderunner.ErrSocketPathTooLong) {
		return refusal("data_dir_too_long", i18n.Err("rpc-errors.data_dir_too_long", i18n.Args{"folder": dataDir}).Error(), map[string]any{"folder": dataDir})
	}
	return err
}

// prepareRunnerProcess launches a detached runner process and exchanges its
// bootstrap resources before the runtime command is started. Both Claude
// headless sessions and future hosted runtimes share this entry.
func (n *Node) prepareRunnerProcess(parent context.Context, id, slot string, resources runnerproto.Resources, withGate bool) (*nodeassistant.Runner, error) {
	if err := runnerPathsFit(n.dir, id); err != nil {
		n.logf("runner conv=%s: %v", short(id), noderunner.CheckSocketPaths(n.dir, id))
		return nil, err
	}
	// One launch per conversation in this process at a time, unified through its launch slot: a retiring or cache-only
	// previous owner is waited out, a genuine live collision gets a structured coded busy refusal. Whatever a runner
	// of another node process left for the conversation is reclaimed first, or its names would fail this launch
	// (noderunner/reclaim.go).
	r := nodeassistant.NewRunner(id, "", n.execution().Output().AttachRunner(id))
	if err := r.Claim(parent, slot); err != nil {
		return nil, err
	}
	if rr, err := noderunner.Reclaim(parent, n.dir, id); err != nil {
		r.Release()
		return nil, err
	} else if rr != noderunner.ReclaimNone {
		n.logf("runner conv=%s: reclaimed what an earlier node left (%s)", short(id), rr)
	}
	if withGate {
		socket, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			r.Release()
			return nil, err
		}
		resources.GateSocket = socket
		r.OnCleanup(closeGate)
	}
	binary, err := os.Executable()
	if err != nil {
		r.Release()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, n.dir, filepath.Join(n.dir, "logs"), id, resources)
	if err != nil {
		r.Release()
		return nil, err
	}
	r.Prepared(prepared)
	r.OnRetire(func() { retireRunnerRecord(n.dir, id) })
	return r, nil
}

func (n *Node) prepareClaudeRunner(parent context.Context, id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*nodeassistant.Runner, nodeassistant.WarmProxy, string, string, error) {
	// The unified slot acquisition inside prepareRunnerProcess waits out a cache-only or retiring previous runner
	// (including the cache-warm sweep's Close) and returns a coded busy refusal only on a live collision.
	resources, route, stamp, cacheOK := n.cacheWarmResources(id, launcher, cwd, settings, configPath, c, e, excluded)
	process, err := n.prepareRunnerProcess(parent, id, id, resources, true)
	if err != nil {
		return nil, nil, "", "", err
	}
	process.Hosts(runnerRuntimeClaude)
	if !cacheOK || process.Endpoints().CacheBase == "" {
		return process, nil, "", "", nil
	}
	breaker := n.cacheWarmPool().Breaker()
	cache := process.Cache(func() {
		if breaker.Trip(route, stamp) {
			n.logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, nodeassistant.CacheWarmCooldown)
		}
	})

	upper, lower := addNoProxy(nodeassistant.CacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return process, cache, upper, lower, nil
}

// reclaimRunnersWait bounds the resident node's startup sweep of runners (AdoptOrReclaimRunners, runner_handover.go):
// each one is given noderunner's own stop window, in parallel, and the sweep never holds up serving for longer than this.
var reclaimRunnersWait = 15 * time.Second

// handoverCapable: a runner-hosted conversation of a runtime with a handover adapter (runnerRuntimes), whose CLI still
// runs and whose runner this process still reads. Only these are handed over; every other process (direct spawning, a
// CLI that ended) keeps the existing behavior.
func handoverCapable(p *nodeassistant.Process) bool {
	return p.RunnerProc() != nil && runnerRuntimeOf(p.RunnerProc().Runtime()) != nil && p.StillHosted()
}

// registeredAssistant: p is a conversation's process, not a warm spare or a retired attempt.
func registeredAssistant(p *nodeassistant.Process) bool {
	o := ownerOf(p, nil)
	return o != nil && o.seat().Registered(p)
}

// recordOf is p's record now, with cursor as its applied sequence.
func recordOf(p *nodeassistant.Process, cursor uint64) runnerRecord {
	runner := p.RunnerProc()
	s, r, execution := p.Stands()
	execution.StartupContext = nil
	rec := runnerRecord{Conv: string(s.ID), RunnerPID: runner.Meta().PID, RunnerStart: runner.Meta().StartTime, LastSeq: cursor, Launcher: s.Launcher, Cwd: s.Cwd,
		Born: s.Born.UTC(), LastActive: s.LastActive.UTC(), ParentTextAt: r.ParentTextAt.UTC(), Mode: s.Mode, Effort: s.Effort, Model: modelExecution{Execution: execution},
		Fingerprint: s.Fingerprint, ProcKey: s.ProcKey, SupervisionRole: execution.SupervisionRole, CatalogDigest: s.CatalogDigest,
		CanBypass: s.CanBypass, Busy: r.Busy, FinalMessage: r.FinalMessage, Context: r.Context, CompactIdleAt: s.CompactIdleAt, DeclaredWindow: s.DeclaredWindow,
		Tasks: r.Tasks, TasksObserved: r.TasksObserved, CodexRoutine: s.CodexRoutine, WritePolicy: s.WritePolicy,
		Categories: s.Categories, CategoriesSet: s.CategoriesKnown, CategoriesFile: s.CategoriesFile, CategoriesLive: r.CategoriesLive,
		Guest: s.Guest, Visitor: s.Visitor, Origin: s.Origin, Endpoint: s.Endpoint, ClaudeVersion: r.ClaudeVersion, ReplyModel: r.ReplyModel,
		Partial: r.Partial, InitSeen: r.InitSeen, Lifecycle: r.Lifecycle, TUI: s.TUI, InputJournal: s.InputJournal, InputLaunch: s.InputLaunch,
		CacheBase: runner.Endpoints().CacheBase, Gate: runner.Endpoints().GateBase != ""}
	if o := ownerOf(p, nil); o != nil {
		if gp := o.gateOwner().Existing(); gp != nil && rec.Gate {
			rec.Leases = gp.LeasesOf(string(s.ID))
		}
	}
	return rec
}

// endpoints is what the recorded runner serves. The gate's forwarder lives in the runner: only "has a gate" matters here.
func (rec runnerRecord) endpoints() runnerproto.Endpoints {
	ends := runnerproto.Endpoints{CacheBase: rec.CacheBase}
	if rec.Gate {
		ends.GateBase = "adopted"
	}
	return ends
}

// Each runtime supplies visitor status on restore because it determines which approvals are allowed.
func (rec runnerRecord) start(agent string, visitor bool, cmd *exec.Cmd, stdin io.WriteCloser, pidStart string) agentexec.ProcessStart {
	born := rec.Born
	if born.IsZero() {
		born = time.Now()
	}
	return agentexec.ProcessStart{ID: agentexec.SessionID(rec.Conv), Agent: agent, Launcher: rec.Launcher, Cwd: rec.Cwd, Cmd: cmd, Stdin: stdin, PIDStart: pidStart,
		Born: born, LastActive: rec.LastActive, Mode: rec.Mode, Effort: rec.Effort, CanBypass: rec.CanBypass,
		Fingerprint: rec.Fingerprint, ProcKey: rec.ProcKey, CatalogDigest: rec.CatalogDigest,
		CodexRoutine: rec.CodexRoutine, WritePolicy: rec.WritePolicy, Categories: rec.Categories, CategoriesKnown: rec.CategoriesSet, InputJournal: rec.InputJournal, InputLaunch: rec.InputLaunch,
		Origin: rec.Origin, Guest: rec.Guest, Visitor: visitor, CompactIdleAt: rec.CompactIdleAt, DeclaredWindow: rec.DeclaredWindow, Endpoint: rec.Endpoint}
}

// run is where the recorded process stood, as far as every runtime's record says it.
func (rec runnerRecord) run() agentexec.ProcessRun {
	return agentexec.ProcessRun{Busy: rec.Busy, FinalMessage: rec.FinalMessage, Context: rec.Context, ParentTextAt: rec.ParentTextAt,
		Partial: rec.Partial, Tasks: rec.Tasks, TasksObserved: rec.TasksObserved}
}

// recordRunners keeps the handover records of this process's runner-hosted conversations current until ctx ends. The
// resident runs it beside its connections (AttachWithTransport); when the exit handover gate is closed the periodic
// records are not written (the startup sweep reclaims the runners instead).
func recordRunners(ctx context.Context) {
	tick := time.NewTicker(runnerRecordEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		runnerHandover.Lock()
		frozen, repair := runnerHandover.frozen, runnerHandover.repair
		runnerHandover.Unlock()
		if runnerHandoverPossible() && !frozen {
			recorded := recordHosted()
			if repair != nil && repair.Finish(recorded) {
				runnerHandover.Lock()
				if runnerHandover.repair == repair {
					runnerHandover.repair = nil
				}
				runnerHandover.Unlock()
			}
		}
	}
}

// recordHosted refreshes every hosted session's record and reports whether all of them are on disk.
func recordHosted() bool {
	runners := recordRunnersOnce()
	return recordCompanionsOnce() && runners // sessionhost_external.go
}

func recordRunnersOnce() bool {
	saved := true
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		if !handoverCapable(p) || !registeredAssistant(p) {
			return true
		}
		o := ownerOf(p, nil)
		rec := recordOf(p, p.RunnerProc().AppliedCursor())
		if adapter, ok := runnerRuntimes[p.RunnerProc().Runtime()].(codexRunner); ok {
			data, err := adapter.checkpoint(p, rec.LastSeq, false)
			if err != nil {
				return true
			}
			rec.AppServer = data
		}
		// Handed over or ended meanwhile: the final word is not this one's.
		if err := writeRunnerRecord(o.dir, rec, func() bool { return handoverCapable(p) }); err != nil {
			o.logf("runner conv=%s: handover record: %v", short(p.ID()), err)
			saved = false
		}
		return true
	})
	return saved
}

// handoverInventory is every registered, handover-capable conversation this process runs now, sorted.
func handoverInventory() []string {
	var out []string
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		if handoverCapable(p) && registeredAssistant(p) {
			out = append(out, p.ID())
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// residentEnd is what the end of the resident node changes outside its processes.
type residentEnd struct{ restartRecords }

// HandOff hands every handover-capable conversation of procs to the next node process through the handover
// state machine (handover.Coordinator.Run) and returns the others, for the caller to stop as before. It runs at a hot
// exit only, after the last connection ended. The snapshot stage lets go of each runner at its exact applied
// cursor and writes generation N+1; the spawn stage is the exit itself: this returns once the state machine is
// there, and the process is replaced. Whatever the outcome, the update transaction records what became of each
// conversation.
func (residentEnd) HandOff(procs []*nodeassistant.Process) []*nodeassistant.Process {
	armed, updateID, dataDir := runnerHandoverArmed()
	if !armed {
		return procs
	}
	for _, p := range procs {
		if o := ownerOf(p, nil); o != nil && o.dir != "" {
			dataDir = o.dir
			break
		}
	}
	if dataDir == "" {
		return procs
	}
	outcomes := map[string]string{}
	host := runnerExit(dataDir)
	handed := make([]bool, len(procs))
	for i, p := range procs {
		r := p.RunnerProc()
		if r == nil {
			continue
		}
		if r.ChildFinished() {
			outcomes[p.ID()] = "finished"
			continue
		}
		outcomes[p.ID()] = "stopped"
		if !handoverCapable(p) {
			continue
		}
		host.Track(p.ID(), sessionhost.ConvID(r.Conv()), r.Runtime(), func() (uint64, bool) {
			cursor, ok := r.HandOff(runnerHandoverWithin)
			if ok {
				handed[i] = true
				p.Gone()
			}
			return cursor, ok
		},
			func(cursor uint64) ([]byte, error) {
				return runnerRuntimeOf(r.Runtime()).handOff(dataDir, p, cursor)
			})
	}
	runRunnerExit(dataDir, updateID, host, handoverWriteHosts(host, exitHerdr(procs)), outcomes)
	var rest []*nodeassistant.Process
	for i, p := range procs {
		if !handed[i] {
			rest = append(rest, p)
		}
	}
	return rest
}

// runnerRuntime is what a runtime adds to the stdio host's handover: its protocol state at the handed-off cursor
// (the snapshot entry's adapter blob) and rebuilding its conversation in the node that takes the session over. A
// conversation is handed over only when its runtime has one (handoverCapable).
type runnerRuntime interface {
	// handOff is p's adapter state at cursor, for the snapshot of a hot exit writing to dataDir.
	handOff(dataDir string, p *nodeassistant.Process, cursor uint64) ([]byte, error)
	// restore rebuilds entry's conversation in n around the stream the handover attached it through.
	restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*nodeassistant.Process, error)
}

// runnerRuntimeClaude names a headless Claude conversation hosted in a runner (Runner.Runtime).
const runnerRuntimeClaude = "claude"

// runnerRuntimes are the runtimes whose runner-hosted conversations are handed over, by Runner.Runtime.
var runnerRuntimes = map[string]runnerRuntime{runnerRuntimeClaude: claudeRunner{}}

// claudeRunner hands a headless Claude conversation over. Its adapter state is its handover record (runnerRecord),
// which a hot exit also leaves as the record file the crash path and an image that predates v2 snapshots read.
type claudeRunner struct{}

func (claudeRunner) handOff(dataDir string, p *nodeassistant.Process, cursor uint64) ([]byte, error) {
	rec := recordOf(p, cursor)
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	runnerRecords.Forget(string(rec.Conv)) // the final word, written whatever was written before
	if err := writeRunnerRecord(dataDir, rec, nil); err != nil {
		log.Printf("node: runner conv=%s: handover record: %v", short(p.ID()), err)
	}
	return data, nil
}

// restore listens on the conversation's gate socket again at the same path, restores its gate addresses, and
// rebuilds its process around the attached runner from the record.
func (claudeRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*nodeassistant.Process, error) {
	var rec runnerRecord
	if err := json.Unmarshal(entry.AdapterBlob, &rec); err != nil {
		return nil, fmt.Errorf("adapter state: %w", err)
	}
	id := string(entry.Conv)
	if rec.Conv != id {
		return nil, errors.New("adapter state names another conversation")
	}
	dataDir := n.dir
	runner := nodeassistant.NewRunner(id, entry.Runtime, n.execution().Output().AttachRunner(id))
	if err := runner.Claim(ctx, id); err != nil {
		return nil, err
	}
	releaseGates := func() {}
	if rec.Gate {
		if err := noderunner.ReleaseGate(ctx, n.dir, id); err != nil {
			runner.Release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		_, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			runner.Release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		runner.OnCleanup(closeGate)
		if len(rec.Leases) > 0 {
			if releaseGates, err = n.gates().RestoreLeases(id, rec.Leases); err != nil {
				runner.Release()
				return nil, fmt.Errorf("gate addresses: %w", err)
			}
		}
	}
	client, meta := s.client, s.meta
	// Inputs go on numbered above what the runner already wrote to the CLI, whichever node wrote them.
	runner.ContinueInputs(max(entry.InSeq, client.InSeq()))
	runner.OnRetire(func() { retireRunnerRecord(dataDir, id) })
	runner.Reaches(rec.endpoints())
	runner.Attach(client, meta, entry.OutSeq)
	cmd := &exec.Cmd{Dir: rec.Cwd}
	if meta.ChildPID > 1 && (meta.ChildStartTime != "" || procStartMark(os.Getpid()) == "") {
		cmd.Process, _ = os.FindProcess(meta.ChildPID)
	}
	var cacheProxy nodeassistant.WarmProxy
	if rec.CacheBase != "" {
		cacheProxy = runner.Cache(nil)
	}
	rec.Model.SupervisionRole = rec.SupervisionRole
	start := rec.start("claude", rec.Visitor, cmd, runner, meta.ChildStartTime)
	start.CategoriesFile, start.TUI = rec.CategoriesFile, rec.TUI
	run := rec.run()
	run.InitSeen, run.Lifecycle, run.CategoriesLive, run.ClaudeVersion, run.ReplyModel = rec.InitSeen, rec.Lifecycle, rec.CategoriesLive, rec.ClaudeVersion, rec.ReplyModel
	p := nodeassistant.NewProcess(start, run, rec.Model.Execution, nil)
	p.WatchedOn(runner, cacheProxy, true)
	p.Started() // its CLI started long ago, in the earlier process
	// Prepare can stop an unregistered process as soon as it is visible.
	n.publishSession(p)
	p.Lives()
	if cacheProxy != nil && !rec.Visitor {
		n.cacheWarmPool().Put(id, cacheProxy, rec.Launcher, rec.Model.Execution, n.executionFingerprint(rec.Launcher, modelExecution{}))
	}
	p.Watch(releaseGates)
	return p, nil
}

// restoreRunner rebuilds one attached session through its runtime and puts it in the keeper. A session no runtime
// can rebuild is released: nothing else would ever read it.
func (n *Node) restoreRunner(ctx context.Context, host sessionhost.Host, e sessionhost.Hosted, s sessionhost.Stream) bool {
	if e.Companion {
		return n.restoreCompanion(ctx, host, e, s) // sessionhost_external.go
	}
	conv := string(e.Conv)
	var p *nodeassistant.Process
	err := fmt.Errorf("no runtime %q", e.Runtime)
	rs, ok := s.(*runnerHostStream)
	if !ok {
		err = errors.New("not a runner stream")
	} else if rt := runnerRuntimeOf(e.Runtime); rt != nil {
		p, err = rt.restore(ctx, n, e, rs)
	}
	if err != nil {
		_ = s.Close()
		n.logf("runner conv=%s: take over failed (%v): released", short(conv), err)
		retireRunnerRecord(n.dir, conv)
		if rerr := host.Release(ctx, e.Ref(), "take over failed"); rerr != nil {
			n.logf("runner conv=%s: release after a failed take over: %v", short(conv), rerr)
		}
		return false
	}
	n.logf("runner conv=%s: taken over at seq %d", short(p.ID()), e.OutSeq)
	return true
}

// handoverReport is node.info's handover: the report of the handover this image took its sessions over from (nil:
// none, or a node that does not announce session_host_v1, which the hub then never asks for one).
func (n *Node) handoverReport() *sessionhost.Report {
	if !n.announcesHotUpdate() {
		return nil
	}
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	if r := runnerHandover.report; r != nil {
		c := *r
		c.Missing, c.Unexpected = slices.Clone(r.Missing), slices.Clone(r.Unexpected)
		return &c
	}
	return nil
}

// runnerInventory is node.info's runners: every runner-hosted conversation this resident process reads (nil for a
// node serving one connection, which keeps no resident keeper).
func (n *Node) runnerInventory() []proto.NodeRunner {
	if n.handsOn == nil {
		return nil
	}
	out := []proto.NodeRunner{}
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		if handoverCapable(p) && registeredAssistant(p) {
			out = append(out, proto.NodeRunner{Session: p.ID(), RunnerVersion: p.RunnerProc().Meta().BinaryVersion, Protocol: 1, Since: p.StartedWith().Born.UTC()})
		}
		return true
	})
	slices.SortFunc(out, func(a, b proto.NodeRunner) int { return strings.Compare(a.Session, b.Session) })
	return out
}

// runnerCounts is node.info's runners_before and runners_reattached for the hot update this image adopted under:
// both nil without one (or without the capability), explicit zeroes for an empty inventory.
func (n *Node) runnerCounts() (before, reattached *int) {
	if !n.announcesHotUpdate() {
		return nil, nil
	}
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	tx := runnerHandover.tx
	if tx == nil {
		return nil, nil
	}
	b, r := tx.counts()
	return &b, &r
}

// announcesHotUpdate reports whether this resident node runs the verified session-host deployment flow: it keeps a
// keeper (sessions outlive a connection), can take updates, and hands its hosted sessions over at the update's exit
// (runnerHandoverPossible). Such a node announces only session_host_v1, with node.info.handover for the hub's strict
// verification (devices/deploy_rpc.go). The legacy node_runner_v1 and node_hot_update_v1 capability names are wire
// identifiers retained for older nodes and the Hub's legacy deployment path (removed with deploy_legacy.go);
// the current node no longer announces them. On Windows the gate stays closed while its supervisor's Job Object forbids
// runner breakaway (fail-closed).
func (n *Node) announcesHotUpdate() bool {
	if n.handsOn == nil || !runnerHandoverPossible() || n.updater == nil {
		return false
	}
	ok, _ := n.updater.Capability()
	return ok
}

func (n *Node) installRunnerAdoptions() {
	herdr := n.handoverHerdr()
	handoverHerdr.Store(herdr)
	adoption := runnerAdoption{dir: n.dir, version: n.Version, logf: n.logf,
		restore: n.restoreRunner, hosts: func(h sessionhost.Host, snap sessionhost.Snapshot) []sessionhost.Host {
			return handoverReadHosts(h, snap, herdr)
		}, record: recordHosted}
	if adoption.install() {
		// One bounded retry before keeper adoption. Even if storage is still
		// unavailable, verified streams can resume without confirming the update.
		adoption.install()
	}
}
