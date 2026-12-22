package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// runnerSlots (runner_slot.go) is the single per-conversation launch gate: it holds the active *runnerProcess per
// conversation id and makes every stop/reap/retire path wait for the previous runner to retire before a replacement
// spawns. Reclaim never touches a slot whose runner this process owns.

type assistantCacheProxy interface {
	BaseURL() string
	Input()
	Confirm(string)
	Forget()
	Close()
	CloseListener()
	Discarded() bool
	Tripped() bool
	Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool)
}

// runnerInputs is the last input sequence each runner-hosted conversation's runner wrote to its CLI, as far as this
// process knows: runnerProcess.Write numbers each input one above it, and the runner writes a sequence at most once,
// so an input a handover or a rollback replays never reaches the CLI twice. A node that takes a session over restores
// it from the handover's cursor and the runner's own watermark (runnerRuntime.restore).
var runnerInputs = handover.NewInSeqTracker()

// runnerProcess is the common stdio/wait/signal adapter for hosted runtimes. It has one event reader. A node process
// that ends for a hot update hands it over (handOff) instead of stopping it, and the next one takes it over through
// the handover state machine, re-dialing with the applied cursor (runner_handover.go).
type runnerProcess struct {
	conv      string               // the conversation it hosts ("" numbers no input)
	runtime   string               // what its child is (runnerRuntimes), recorded in the runner's metadata
	slot      string               // launch slot key, guarded by runnerSlotTable.mu
	inputMu   sync.Mutex           // one input numbered and written at a time
	prepared  *noderunner.Prepared // nil for a runner taken over
	client    *noderunner.Client
	meta      runnerproto.Metadata
	ends      runnerproto.Endpoints
	childPID  int
	runnerPID int
	streams   *sessionexec.RunnerStreams
	// runnerCursor is this lineage's resident sessionexec Runner lane (nil for
	// standalone/hosted runners not wired to a Node directory).
	runnerCursor   *sessionexec.Cursor
	stdout, stderr io.ReadCloser
	done           chan struct{}
	childDone      chan struct{}
	childOnce      sync.Once
	handedOff      atomic.Bool
	// retiring is set as soon as this runner is asked to stop or its cache is closed; acquireRunnerSlot waits on
	// done for a retiring previous owner instead of rejecting the replacement.
	retiring       atomic.Bool
	cacheDiscarded bool
	cacheTripped   bool
	onCacheTrip    func()
	mu             sync.Mutex
	err            error
	exitCode       int
	cleanup        func()
	retire         func() // removes its handover record once it ended here (runner_handover.go); nil for none
	cacheSeq       uint64
	cachePending   map[string]chan struct{}
}

func (r *runnerProcess) Write(b []byte) (int, error) {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.conv == "" {
		if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: b}); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	conv := sessionhost.ConvID(r.conv)
	seq := runnerInputs.Written(conv) + 1
	if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Seq: seq, Data: b}); err != nil {
		return 0, err
	}
	runnerInputs.Restore(conv, seq)
	return len(b), nil
}
func (r *runnerProcess) Close() error { return r.signal(false) }

// beginRetire marks the runner as stopping so a concurrent slot acquisition waits for its done signal instead of
// treating the replacement as a live collision. It is idempotent.
func (r *runnerProcess) beginRetire() { r.retiring.Store(true) }

func (r *runnerProcess) signal(force bool) error {
	r.beginRetire()
	signal := "term"
	if force {
		signal = "kill"
	}
	return r.client.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: signal})
}
func (r *runnerProcess) wait() error { <-r.childDone; r.mu.Lock(); defer r.mu.Unlock(); return r.err }
func (r *runnerProcess) start(ctx context.Context, child runnerproto.Child) error {
	if child.Runtime == "" {
		child.Runtime = r.runtime
	}
	c, meta, err := r.prepared.Launch(ctx, child)
	if err != nil {
		return err
	}
	r.attach(c, meta, 0)
	return nil
}

// attach makes c the runner's control connection and reads its events, the first one after cursor base.
func (r *runnerProcess) attach(c *noderunner.Client, meta runnerproto.Metadata, base uint64) {
	r.client = c
	r.meta = meta
	r.childPID = meta.ChildPID
	r.runnerPID = meta.PID
	r.streams = sessionexec.NewRunnerStreams(base)
	if r.runnerCursor != nil {
		r.streams.BindCursor(r.runnerCursor)
	}
	r.stdout, r.stderr = r.streams.Reader(sessionexec.RunnerStdout), r.streams.Reader(sessionexec.RunnerStderr)
	go func() {
		defer func() {
			if r.handedOff.Load() {
				// The runner, its CLI and its names belong to the next node process now: no exit, no stop, no cleanup
				// of anything but this process's own gate listener and ownership.
				_ = c.Close()
				r.cleanup()
				close(r.done)
				return
			}
			r.beginRetire()
			if r.conv != "" {
				// Before the cleanup frees the conversation for a new runner, whose inputs start again from 1.
				runnerInputs.Forget(sessionhost.ConvID(r.conv))
			}
			r.streams.CloseWrite()
			_ = c.Close()
			if r.prepared != nil {
				r.prepared.Wait()
			} else {
				noderunner.Settle(r.meta)
			}
			r.finishChild()
			if r.retire != nil {
				r.retire() // after finishChild: no record write of this runner follows (handoverCapable)
			}
			// A lost control stream can end before its child. Keep the launch slot through child cleanup.
			r.cleanup()
			close(r.done)
		}()
		heartbeat := time.NewTicker(30 * time.Second)
		defer heartbeat.Stop()
		heartbeatDone := make(chan struct{})
		defer close(heartbeatDone)
		go func() {
			for {
				select {
				case <-heartbeat.C:
					_ = c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat})
				case <-heartbeatDone:
					return
				}
			}
		}()
		for {
			event, err := c.Next()
			if r.handedOff.Load() {
				return
			}
			if err != nil {
				r.mu.Lock()
				if !r.childFinished() {
					r.err = err
				}
				r.mu.Unlock()
				return
			}
			switch event.Type {
			case runnerproto.EventCache:
				r.mu.Lock()
				ch := r.cachePending[event.Token]
				delete(r.cachePending, event.Token)
				r.cacheDiscarded = event.Discarded
				var onTrip func()
				if event.Tripped && !r.cacheTripped {
					r.cacheTripped = true
					onTrip = r.onCacheTrip
				}
				r.mu.Unlock()
				if ch != nil {
					close(ch)
				}
				if onTrip != nil {
					onTrip()
				}
			case runnerproto.EventOutput:
				stream := sessionexec.RunnerStdout
				if event.Stream == "stderr" {
					stream = sessionexec.RunnerStderr
				}
				if err = r.streams.Hand(stream, event.Seq, append(event.Data, '\n')); err != nil {
					if !r.handedOff.Load() {
						_ = r.signal(true)
					}
					return
				}
			case runnerproto.EventExit:
				r.mu.Lock()
				r.exitCode = event.ExitCode
				if event.Message != "" {
					r.err = errors.New("runner child ended")
				}
				r.mu.Unlock()
				if r.endpoints().CacheBase == "" {
					return
				}
				r.finishChild()
				if r.retire != nil {
					r.retire() // only its cache goes on: nothing to hand over any more
				}
			// Keep reading cache acknowledgements after the CLI is released.
			case runnerproto.EventError:
				r.mu.Lock()
				r.err = errors.New("runner protocol failed")
				r.mu.Unlock()
				return
			}
		}
	}()
}

// handOff leaves the runner, its CLI and its journal running for the next node process and stops this one reading
// it: the control connection closes (the runner just loses its controller), whatever was read but not handed to the
// line readers is dropped (it stays in the runner's journal), and the readers get no end. It returns the applied
// cursor the next process re-dials with, and false when there is nothing to hand over: the CLI already ended, or the
// control connection is gone. The process ends right after (a hot update's exec); nothing of this runner is used again.
func (r *runnerProcess) handOff(within time.Duration) (uint64, bool) {
	if r.client == nil || r.childFinished() {
		return 0, false
	}
	select {
	case <-r.done:
		return 0, false // the event reader had already ended: the runner is gone or failed
	default:
	}
	if r.handedOff.Swap(true) {
		return 0, false
	}
	deadline := time.Now().Add(within)
	_ = r.client.Close()
	timer := time.NewTimer(within)
	select {
	case <-r.done:
	case <-timer.C:
	}
	timer.Stop()
	r.streams.Settle(deadline) // the readers finish the lines they hold, so those count as applied
	r.streams.Halt()
	return r.streams.Cursor(), true
}

// appliedCursor is how far this process applied the runner's output so far (runner_handover.go records it).
func (r *runnerProcess) appliedCursor() uint64 {
	if r.streams == nil {
		return 0
	}
	return r.streams.Cursor()
}

type runnerCache struct {
	process *runnerProcess
	base    string
}

func (p *runnerCache) BaseURL() string { return p.base }
func (p *runnerCache) send(c runnerproto.CacheControl) {
	p.process.mu.Lock()
	client := p.process.client
	p.process.mu.Unlock()
	if client != nil {
		data, _ := json.Marshal(c)
		_ = client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: data})
	}
}
func (p *runnerCache) Input() { p.send(runnerproto.CacheControl{Action: "input"}) }
func (p *runnerCache) Confirm(id string) {
	p.send(runnerproto.CacheControl{Action: "confirm", Message: id})
}
func (p *runnerCache) Forget() {
	p.send(runnerproto.CacheControl{Action: "forget"})
}
func (p *runnerCache) Close() {
	if p.process.client == nil || p.process.handedOff.Load() {
		return
	}
	p.process.beginRetire()
	p.send(runnerproto.CacheControl{Action: "close"})
	select {
	case <-p.process.done:
	case <-time.After(10 * time.Second):
	}
}
func (p *runnerCache) CloseListener() { p.send(runnerproto.CacheControl{Action: "close-listener"}) }
func (p *runnerCache) Discarded() bool {
	p.process.mu.Lock()
	defer p.process.mu.Unlock()
	select {
	case <-p.process.done:
		return true
	default:
	}
	return p.process.cacheDiscarded
}
func (p *runnerCache) Tripped() bool {
	p.process.mu.Lock()
	defer p.process.mu.Unlock()
	return p.process.cacheTripped
}
func (p *runnerCache) Tick(ctx context.Context, now time.Time, policy *assistantwire.CacheKeepalive, idle bool) {
	r := p.process
	r.mu.Lock()
	if r.client == nil {
		r.mu.Unlock()
		return
	}
	r.cacheSeq++
	token := strconv.FormatUint(r.cacheSeq, 10)
	ch := make(chan struct{})
	if r.cachePending == nil {
		r.cachePending = map[string]chan struct{}{}
	}
	r.cachePending[token] = ch
	r.mu.Unlock()
	defer func() { r.mu.Lock(); delete(r.cachePending, token); r.mu.Unlock() }()
	data, _ := json.Marshal(runnerproto.CacheControl{Action: "tick", Now: now, Policy: policy, Idle: idle})
	if r.client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Token: token, Data: data}) != nil {
		return
	}
	timer := time.NewTimer(2*time.Minute + 10*time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-r.done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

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
func (n *Node) prepareRunnerProcess(parent context.Context, id, slot string, resources runnerproto.Resources, withGate bool) (*runnerProcess, error) {
	if err := runnerPathsFit(n.dir, id); err != nil {
		n.logf("runner conv=%s: %v", short(id), noderunner.CheckSocketPaths(n.dir, id))
		return nil, err
	}
	// One launch per conversation in this process at a time, unified through runnerSlots: a retiring or cache-only
	// previous owner is waited out, a genuine live collision gets a structured coded busy refusal. Whatever a runner
	// of another node process left for the conversation is reclaimed first, or its names would fail this launch
	// (noderunner/reclaim.go).
	r := &runnerProcess{conv: id, runnerCursor: n.execution().Output().AttachRunner(id)}
	if err := runnerSlots.acquireRunnerSlot(parent, slot, r); err != nil {
		return nil, err
	}
	releaseSlot := func() { runnerSlots.release(r) }
	r.cleanup = releaseSlot
	if rr, err := noderunner.Reclaim(parent, n.dir, id); err != nil {
		r.cleanup()
		return nil, err
	} else if rr != noderunner.ReclaimNone {
		n.logf("runner conv=%s: reclaimed what an earlier node left (%s)", short(id), rr)
	}
	if withGate {
		socket, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			r.cleanup()
			return nil, err
		}
		resources.GateSocket = socket
		r.cleanup = func() { closeGate(); releaseSlot() }
	}
	binary, err := os.Executable()
	if err != nil {
		r.cleanup()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, n.dir, filepath.Join(n.dir, "logs"), id, resources)
	if err != nil {
		r.cleanup()
		return nil, err
	}
	r.prepared = prepared
	r.ends = prepared.Endpoints()
	r.retire = func() { retireRunnerRecord(n.dir, id) }
	return r, nil
}

// endpoints returns the local cache/gate addresses announced during bootstrap.
func (r *runnerProcess) endpoints() runnerproto.Endpoints {
	return r.ends
}

// abort tears down an unstarted runner preparation and its gate listener.
func (r *runnerProcess) abort() {
	if r.client != nil || r.prepared == nil {
		return
	}
	_ = r.prepared.Close()
	r.cleanup()
}

// exitStatus returns the hosted child's exit code after wait returns.
func (r *runnerProcess) exitStatus() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exitCode
}

func (n *Node) prepareClaudeRunner(parent context.Context, id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*runnerProcess, assistantCacheProxy, string, string, error) {
	// The unified slot acquisition inside prepareRunnerProcess waits out a cache-only or retiring previous runner
	// (including the cache-warm sweep's Close) and returns a coded busy refusal only on a live collision.
	resources, route, stamp, cacheOK := n.cacheWarmResources(id, launcher, cwd, settings, configPath, c, e, excluded)
	process, err := n.prepareRunnerProcess(parent, id, id, resources, true)
	if err != nil {
		return nil, nil, "", "", err
	}
	process.runtime = runnerRuntimeClaude
	if !cacheOK || process.endpoints().CacheBase == "" {
		return process, nil, "", "", nil
	}
	b := n.cacheWarmPool()
	process.onCacheTrip = func() {
		if b.tripCacheWarm(route, stamp) {
			n.logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, cacheWarmCooldown)
		}
	}
	upper, lower := addNoProxy(cacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return process, &runnerCache{process: process, base: process.endpoints().CacheBase}, upper, lower, nil
}

// Only local gate proxy bases are changed; credentials never enter runner resources.
func runnerGateEnv(env []string, base string, local string) []string {
	out := append([]string(nil), env...)
	for i, entry := range out {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "http" && u.Host == local {
			out[i] = k + "=" + base + u.RequestURI()
		}
	}
	return out
}

func (r *runnerProcess) childFinished() bool {
	select {
	case <-r.childDone:
		return true
	default:
		return false
	}
}
func (r *runnerProcess) finishChild() {
	r.childOnce.Do(func() { r.streams.CloseWrite(); close(r.childDone) })
}

// reclaimRunnersWait bounds the resident node's startup sweep of runners (AdoptOrReclaimRunners, runner_handover.go):
// each one is given noderunner's own stop window, in parallel, and the sweep never holds up serving for longer than this.
var reclaimRunnersWait = 15 * time.Second

// The adapter is the only part of the handover that sees a conversation
// process. The coordinator works with runner identities, streams and cursors.
type runnerLeases interface {
	leasesOf(string) []runnerGateLease
}

func (k *assistantKeeper) runnerLeases() runnerLeases {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gp == nil {
		return nil
	}
	return k.gp
}

// handoverCapable: a runner-hosted conversation of a runtime with a handover adapter (runnerRuntimes), whose CLI still
// runs and whose runner this process still reads. Only these are handed over; every other process (direct spawning, a
// CLI that ended) keeps the existing behavior.
func (p *assistantProc) handoverCapable() bool {
	r := p.runner
	if r == nil || runnerRuntimeOf(r.runtime) == nil || r.client == nil || r.handedOff.Load() || r.childFinished() || p.stopped.Load() || !p.attributable() {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// registered: p is a conversation of its owner or of the resident's keeper, not a warm spare or a retired attempt.
func (p *assistantProc) registered() bool {
	o := p.owner.Load()
	if o == nil {
		return false
	}
	o.mu.Lock()
	in := o.processes.Session(p.id) == p
	o.mu.Unlock()
	if in || o.keeper() == nil {
		return in
	}
	o.keeper().mu.Lock()
	defer o.keeper().mu.Unlock()
	return o.keeper().sessions.Has(p.id, p)
}

// snapshot is p's record now, with cursor as its applied sequence.
func (p *assistantProc) snapshot(cursor uint64, gp runnerLeases) runnerRecord {
	r := p.runner
	rec := runnerRecord{Conv: p.id, RunnerPID: r.meta.PID, RunnerStart: r.meta.StartTime, LastSeq: cursor, Launcher: p.launcher, Cwd: p.cwd,
		Born: p.born.UTC(), PersonaMCPOnly: p.personaMCPOnly, CodexRoutine: p.codexRoutine, Categories: p.categories.value, CategoriesSet: p.categories.known, Guest: p.guest,
		WritePolicy: p.writeLaunchPolicy, Origin: p.origin, Endpoint: p.endpoint, TUI: p.tui, CacheBase: r.ends.CacheBase, Gate: r.ends.GateBase != ""}
	p.mu.Lock()
	rec.LastActive, rec.ParentTextAt = p.lastActive.UTC(), p.parentTextAt.UTC()
	rec.Mode, rec.Effort, rec.Model, rec.Fingerprint, rec.ProcKey = p.mode, p.effort, p.model, p.fingerprint, p.procKey
	rec.SupervisionRole, rec.CatalogDigest = p.model.SupervisionRole, p.catalogDigest
	rec.Instructions, rec.CanBypass, rec.Busy, rec.FinalMessage = p.instructions, p.canBypass, p.busy, p.finalMessage
	rec.Context, rec.CompactIdleAt, rec.DeclaredWindow = p.context, p.compactIdleAt, p.declaredWindow
	rec.Tasks, rec.TasksObserved = slices.Clone(p.tasks), p.tasksObserved
	rec.ClaudeVersion, rec.ReplyModel, rec.Partial = p.claudeVersion, p.replyModel, p.partial.String()
	rec.InitSeen, rec.Lifecycle = p.initSeen, p.lifecycle
	p.mu.Unlock()
	rec.Model.StartupContext = nil
	if gp != nil && rec.Gate {
		rec.Leases = gp.leasesOf(p.id)
	}
	return rec
}

// recordRunners keeps the handover records of this process's runner-hosted conversations current until ctx ends. The
// resident runs it beside its connections (AttachWithTransport); when the exit handover gate is closed the periodic
// records are not written (the startup sweep reclaims the runners instead).
func recordRunners(ctx context.Context, keeper *assistantKeeper) {
	tick := time.NewTicker(runnerRecordEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		runnerHandover.Lock()
		frozen := runnerHandover.frozen
		runnerHandover.Unlock()
		if runnerHandoverPossible() && !frozen {
			recordRunnersOnce(keeper)
			recordCompanionsOnce() // sessionhost_external.go
		}
	}
}

func recordRunnersOnce(keeper *assistantKeeper) {
	liveAssistants.Range(func(k, _ any) bool {
		p := k.(*assistantProc)
		if !p.handoverCapable() || !p.registered() {
			return true
		}
		o := p.owner.Load()
		gp := keeper.runnerLeases()
		rec := p.snapshot(p.runner.appliedCursor(), gp)
		// Handed over or ended meanwhile: the final word is not this one's.
		if err := writeRunnerRecord(o.dir, rec, p.handoverCapable); err != nil {
			o.logf("runner conv=%s: handover record: %v", short(p.id), err)
		}
		return true
	})
}

// handoverInventory is every registered, handover-capable conversation this process runs now, sorted.
func handoverInventory() []string {
	var out []string
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); p.handoverCapable() && p.registered() {
			out = append(out, p.id)
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// handOffRunners hands every handover-capable conversation of procs to the next node process through the handover
// state machine (handover.Coordinator.Run) and returns the others, for the caller to stop as before. It runs at a hot
// exit only (stopAll), after the last connection ended. The snapshot stage lets go of each runner at its exact applied
// cursor and writes generation N+1; the spawn stage is the exit itself: the keeper returns once the state machine is
// there, and the process is replaced. Whatever the outcome, the update transaction records what became of each
// conversation.
func (k *assistantKeeper) handOffRunners(procs []*assistantProc) []*assistantProc {
	armed, updateID, dataDir := runnerHandoverArmed()
	if !armed {
		return procs
	}
	for _, p := range procs {
		if o := p.owner.Load(); o != nil && o.dir != "" {
			dataDir = o.dir
			break
		}
	}
	if dataDir == "" {
		return procs
	}
	leases := k.runnerLeases()
	outcomes := map[string]string{}
	host := runnerExit(dataDir)
	handed := make([]bool, len(procs))
	for i, p := range procs {
		if p.runner == nil {
			continue
		}
		if p.runner.childFinished() {
			outcomes[p.id] = "finished"
			continue
		}
		outcomes[p.id] = "stopped"
		if !p.handoverCapable() {
			continue
		}
		r := p.runner
		host.Track(p.id, sessionhost.ConvID(r.conv), r.runtime, func() (uint64, bool) {
			cursor, ok := r.handOff(runnerHandoverWithin)
			if ok {
				handed[i] = true
				liveAssistants.Delete(p)
			}
			return cursor, ok
		},
			func(cursor uint64) ([]byte, error) {
				return runnerRuntimeOf(r.runtime).handOff(dataDir, p, cursor, leases)
			})
	}
	runRunnerExit(dataDir, updateID, host, handoverWriteHosts(host, exitHerdr(procs)), outcomes)
	var rest []*assistantProc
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
	handOff(dataDir string, p *assistantProc, cursor uint64, gp runnerLeases) ([]byte, error)
	// restore rebuilds entry's conversation in n around the stream the handover attached it through.
	restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*assistantProc, error)
}

// runnerRuntimeClaude names a headless Claude conversation hosted in a runner (runnerProcess.runtime).
const runnerRuntimeClaude = "claude"

// runnerRuntimes are the runtimes whose runner-hosted conversations are handed over, by runnerProcess.runtime.
var runnerRuntimes = map[string]runnerRuntime{runnerRuntimeClaude: claudeRunner{}}

// claudeRunner hands a headless Claude conversation over. Its adapter state is its handover record (runnerRecord),
// which a hot exit also leaves as the record file the crash path and an image that predates v2 snapshots read.
type claudeRunner struct{}

func (claudeRunner) handOff(dataDir string, p *assistantProc, cursor uint64, gp runnerLeases) ([]byte, error) {
	rec := p.snapshot(cursor, gp)
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	runnerRecords.Forget(string(rec.Conv)) // the final word, written whatever was written before
	if err := writeRunnerRecord(dataDir, rec, nil); err != nil {
		log.Printf("node: runner conv=%s: handover record: %v", short(p.id), err)
	}
	return data, nil
}

// restore listens on the conversation's gate socket again at the same path, restores its gate addresses, and
// rebuilds its process around the attached runner from the record.
func (claudeRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*assistantProc, error) {
	var rec runnerRecord
	if err := json.Unmarshal(entry.AdapterBlob, &rec); err != nil {
		return nil, fmt.Errorf("adapter state: %w", err)
	}
	id := string(entry.Conv)
	if rec.Conv != id {
		return nil, errors.New("adapter state names another conversation")
	}
	dataDir := n.dir
	runner := &runnerProcess{conv: id, runtime: entry.Runtime, ends: runnerproto.Endpoints{CacheBase: rec.CacheBase}, runnerCursor: n.execution().Output().AttachRunner(id)}
	if err := runnerSlots.acquireRunnerSlot(ctx, id, runner); err != nil {
		return nil, err
	}
	release := func() { runnerSlots.release(runner) }
	cleanup := release
	releaseGates := func() {}
	if rec.Gate {
		if err := noderunner.ReleaseGate(ctx, n.dir, id); err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		_, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		cleanup = func() { closeGate(); release() }
		if len(rec.Leases) > 0 {
			if releaseGates, err = n.gates().restoreLeases(id, rec.Leases); err != nil {
				cleanup()
				return nil, fmt.Errorf("gate addresses: %w", err)
			}
		}
	}
	client, meta := s.client, s.meta
	// Inputs go on numbered above what the runner already wrote to the CLI, whichever node wrote them.
	runnerInputs.Restore(entry.Conv, max(entry.InSeq, client.InSeq()))
	runner.cleanup = cleanup
	runner.retire = func() { retireRunnerRecord(dataDir, id) }
	if rec.Gate {
		runner.ends.GateBase = "adopted" // the forwarder lives in the runner; only "has a gate" matters here
	}
	runner.attach(client, meta, entry.OutSeq)
	cmd := &exec.Cmd{Dir: rec.Cwd}
	if meta.ChildPID > 1 && (meta.ChildStartTime != "" || procStartMark(os.Getpid()) == "") {
		cmd.Process, _ = os.FindProcess(meta.ChildPID)
	}
	var cacheProxy assistantCacheProxy
	if rec.CacheBase != "" {
		cacheProxy = &runnerCache{process: runner, base: rec.CacheBase}
	}
	rec.Model.SupervisionRole = rec.SupervisionRole
	p := &assistantProc{runner: runner, cacheProxy: cacheProxy, id: id, agent: "claude", launcher: rec.Launcher, cwd: rec.Cwd, cmd: cmd, stdin: runner,
		exited: make(chan struct{}), exitDone: make(chan struct{}), ready: make(chan struct{}), stderrDone: make(chan struct{}), born: rec.Born, lastActive: rec.LastActive, parentTextAt: rec.ParentTextAt,
		mode: rec.Mode, effort: rec.Effort, canBypass: rec.CanBypass, model: rec.Model, fingerprint: rec.Fingerprint, procKey: rec.ProcKey,
		instructions: rec.Instructions, catalogDigest: rec.CatalogDigest, personaMCPOnly: rec.PersonaMCPOnly, categories: sessionCategoriesState{value: rec.Categories, known: rec.CategoriesSet},
		writeLaunchPolicy: rec.WritePolicy,
		guest:             rec.Guest, origin: rec.Origin, compactIdleAt: rec.CompactIdleAt, declaredWindow: rec.DeclaredWindow, endpoint: rec.Endpoint, tui: rec.TUI,
		busy: rec.Busy, finalMessage: rec.FinalMessage, context: rec.Context, tasks: slices.Clone(rec.Tasks), tasksObserved: rec.TasksObserved,
		claudeVersion: rec.ClaudeVersion, replyModel: rec.ReplyModel, initSeen: rec.InitSeen, lifecycle: rec.Lifecycle,
		pidStart: meta.ChildStartTime}
	if p.born.IsZero() {
		p.born = time.Now()
	}
	p.partial.WriteString(rec.Partial)
	p.started() // its CLI started long ago, in the earlier process
	n.bindOwner(p)
	liveAssistants.Store(p, struct{}{})
	if cacheProxy != nil {
		n.cacheWarmPool().put(id, cacheProxy, rec.Launcher, rec.Model, n.executionFingerprint(rec.Launcher, modelExecution{}))
	}
	go watchAssistantStderr(log.New(io.Discard, "", 0), p, runner.stderr)
	go n.readAssistant(p, runner.stdout)
	go n.watchClaudeExit(p, cmd, cacheProxy, func() {}, func() {}, releaseGates)
	return p, nil
}

// restoreRunner rebuilds one attached session through its runtime and puts it in the keeper. A session no runtime
// can rebuild is released: nothing else would ever read it.
func (n *Node) restoreRunner(ctx context.Context, host sessionhost.Host, e sessionhost.Hosted, s sessionhost.Stream) bool {
	if e.Companion {
		return n.restoreCompanion(ctx, host, e, s) // sessionhost_external.go
	}
	conv := string(e.Conv)
	var p *assistantProc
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
	n.publishSession(p) // W6-3a F6: keyed view + Resident authority in one direct birth
	n.logf("runner conv=%s: taken over at seq %d", short(p.id), e.OutSeq)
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
	if n.keeper() == nil {
		return nil
	}
	out := []proto.NodeRunner{}
	liveAssistants.Range(func(k, _ any) bool {
		p := k.(*assistantProc)
		if p.handoverCapable() && p.registered() {
			out = append(out, proto.NodeRunner{Session: p.id, RunnerVersion: p.runner.meta.BinaryVersion, Protocol: 1, Since: p.born.UTC()})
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
	if n.keeper() == nil || !runnerHandoverPossible() || n.updater == nil {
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
		}}
	adoption.install()
}
