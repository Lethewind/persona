package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The stdio session host (noderunner) for what is not a Claude conversation (docs/operations/node-update.md "Session
// host handover"): the Antigravity companion (companion.mjs), a long-lived host entry that serves no single
// conversation and is listed under a snapshot's companions, and external adapters (persona_ext_*), conversations
// that speak Claude's stream-json through an adapter command. Both run in a runner of their own, so they outlive the
// node process; a hot exit hands them to the next one through the same state machine as every runner
// (runner_handover.go), and what the host does not know travels as the entry's adapter state:
//
//   - a companion: its instance id and its runtime.sock registration (agyCompanionState);
//   - an external adapter: the adapter protocol version, the target id and its revision, around the conversation's
//     handover record (externalAdapterState).
//
// Nothing here waits for a session to be idle and nothing branches on the platform: the runner keeps the process
// alive, and the next node attaches to it again.

// agyCompanionRuntime names the Antigravity companion in a runner's metadata and in a snapshot entry.
const agyCompanionRuntime = "agy-companion"

// externalRuntimePrefix starts the runtime of a runner-hosted external adapter: external:<adapter id>.
const externalRuntimePrefix = "external:"

// Adapter state schemas; each is frozen like persona.handover/v2: later versions only add optional fields.
const (
	agyCompanionStateSchema    = "persona.agy-companion/v1"
	externalAdapterStateSchema = "persona.external-adapter/v1"
)

// runnerRuntimeOf is the runtime adapter for a runner-hosted conversation's runtime (runnerProcess.runtime,
// sessionhost.Hosted.Runtime): the registered ones, and every external:<adapter id>. nil for a runtime that is not
// handed over.
func runnerRuntimeOf(runtime string) runnerRuntime {
	if rt := runnerRuntimes[runtime]; rt != nil {
		return rt
	}
	if id, ok := strings.CutPrefix(runtime, externalRuntimePrefix); ok && id != "" {
		return externalRunner{}
	}
	return nil
}

// externalRuntime is the runtime of a runner hosting adapter's conversations.
func externalRuntime(adapter string) string { return externalRuntimePrefix + adapter }

// launchHostedProcess starts child in a runner of its own under dataDir as conv: the stdio host's launch for a
// process the node does not read as a Claude conversation (no gate socket, no prompt cache). The runner keeps it alive
// across node processes; the returned process reads its output until the child ends or the process is handed off.
func launchHostedProcess(parent context.Context, dataDir, conv, runtime string, child runnerproto.Child) (*runnerProcess, error) {
	if err := runnerPathsFit(dataDir, conv); err != nil {
		return nil, err
	}
	r := &runnerProcess{conv: conv, runtime: runtime}
	if err := runnerSlots.acquireRunnerSlot(parent, conv, r); err != nil {
		return nil, err
	}
	release := func() { runnerSlots.release(r) }
	r.cleanup = release
	if _, err := noderunner.Reclaim(parent, dataDir, conv); err != nil {
		r.cleanup()
		return nil, err
	}
	binary, err := os.Executable()
	if err != nil {
		r.cleanup()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, dataDir, filepath.Join(dataDir, "logs"), conv, runnerproto.Resources{})
	if err != nil {
		r.cleanup()
		return nil, err
	}
	r.prepared = prepared
	child.Runtime = runtime
	if err := r.start(ctx, child); err != nil {
		r.abort()
		return nil, err
	}
	return r, nil
}

// hostedCompanion is a long-lived runner-hosted process this node process supervises that serves no single
// conversation. state is its adapter state, at a hot exit and in its periodic record; dataDir holds its runner.
type hostedCompanion struct {
	runner  *runnerProcess
	state   func() ([]byte, error)
	dataDir string
}

// liveCompanions are the companions this process supervises now, by their runner's conversation name.
var liveCompanions sync.Map // string -> *hostedCompanion

// companionRestorers rebuild a companion of a runtime in the node that takes it over, around the stream the handover
// attached it through. It returns an error for a companion it cannot keep; the caller releases it.
var companionRestorers = map[string]func(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) error{
	agyCompanionRuntime: restoreAgyCompanion,
}

// companionRuntime says whether a runner's recorded runtime is a companion's: the one place a hosted entry's role
// comes from, for the snapshot a hot exit writes, the stdio host's list a take over verifies against, and the crash
// path's records.
func companionRuntime(runtime string) bool {
	_, ok := companionRestorers[runtime]
	return ok
}

// companionRecord is what a node process leaves about a companion it supervises for the next one, should it be killed
// outright with no hot exit to write a generation (a crash, SIGKILL): the exact runner, the output it applied and the
// adapter state a hot exit would have written. It holds no message text and no credentials. The next node makes a
// companion entry of it (importLegacyRunnerRecords) instead of reclaiming a runner that kept the companion alive.
type companionRecord struct {
	Conv        string          `json:"conv"`
	Runtime     string          `json:"runtime"`
	RunnerPID   int             `json:"runner_pid"`
	RunnerStart string          `json:"runner_start"`
	LastSeq     uint64          `json:"last_seq"`
	State       json.RawMessage `json:"state"`
}

// companionRecordDir keeps the companion records beside the conversations' (runnerHandoverDir), apart from them.
func companionRecordDir(dataDir string) string {
	return filepath.Join(runnerHandoverDir(dataDir), "companions")
}

func companionRecordPath(dataDir, conv string) string {
	return filepath.Join(companionRecordDir(dataDir), conv+".json")
}

// companionRecordKey is a companion record's key in runnerRecords.written.
func companionRecordKey(conv string) string { return "companion:" + conv }

// recordCompanion writes c's record unless it is what was written last, or c was handed off or is no longer
// supervised by this process meanwhile.
func recordCompanion(c *hostedCompanion) error {
	r := c.runner
	if c.dataDir == "" || r == nil || r.handedOff.Load() {
		return nil
	}
	state, err := c.state()
	if err != nil {
		return err
	}
	data, err := json.Marshal(companionRecord{Conv: r.conv, Runtime: r.runtime, RunnerPID: r.meta.PID, RunnerStart: r.meta.StartTime,
		LastSeq: r.appliedCursor(), State: state})
	if err != nil {
		return err
	}
	key := companionRecordKey(r.conv)
	still := func() bool {
		v, ok := liveCompanions.Load(r.conv)
		return ok && v.(*hostedCompanion) == c && !r.handedOff.Load()
	}
	return runnerRecords.Write(key, companionRecordPath(c.dataDir, r.conv), data, still)
}

// recordCompanionsOnce refreshes the record of every companion this process supervises (recordRunners).
func recordCompanionsOnce() {
	liveCompanions.Range(func(k, v any) bool {
		if err := recordCompanion(v.(*hostedCompanion)); err != nil {
			log.Printf("node: companion %s: handover record: %v", k, err)
		}
		return true
	})
}

// readCompanionRecords reads every companion record under dataDir, removing the unreadable ones and temporary files.
func readCompanionRecords(dataDir string, logf func(string, ...any)) map[string]companionRecord {
	out := map[string]companionRecord{}
	dir := companionRecordDir(dataDir)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		conv, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(e.Name(), ".") {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
			continue
		}
		path := companionRecordPath(dataDir, conv)
		var rec companionRecord
		b, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err == nil && rec.Conv != conv {
			err = errors.New("record names another companion")
		}
		if err == nil && !companionRuntime(rec.Runtime) {
			err = fmt.Errorf("no companion runtime %q", rec.Runtime)
		}
		if err != nil {
			logf("companion %s: unreadable handover record dropped: %v", conv, err)
			_ = os.Remove(path)
			continue
		}
		out[conv] = rec
	}
	return out
}

// handOffCompanions lets go of every companion this process supervises for a hot exit's snapshot, each one at the
// exact cursor its output was read to, in the background beside the conversations' own hand off. The function it
// returns waits for that and makes each one a companion entry, with its adapter state, of the runner it runs in
// (onDisk, the runners as the host lists them). It also returns the companions it could not hand over whose runner
// still exists: the exit reclaims them, or the next node would find a runner its snapshot does not list.
func handOffCompanions() sessionexec.CompanionSnapshot {
	var companions []*hostedCompanion
	liveCompanions.Range(func(_, v any) bool {
		companions = append(companions, v.(*hostedCompanion))
		return true
	})
	type handedOff struct {
		c      *hostedCompanion
		cursor uint64
		ok     bool
	}
	results := make([]handedOff, len(companions))
	var wg sync.WaitGroup
	for i, c := range companions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cursor, ok := c.runner.handOff(runnerHandoverWithin)
			results[i] = handedOff{c, cursor, ok}
		}()
	}
	return func(onDisk map[sessionhost.ConvID]sessionhost.Hosted) (entries []sessionhost.Hosted, release []string) {
		wg.Wait()
		for _, r := range results {
			conv := r.c.runner.conv
			liveCompanions.Delete(conv)
			e, found := onDisk[sessionhost.ConvID(conv)]
			if !r.ok {
				if found {
					release = append(release, conv)
				}
				continue
			}
			state, err := r.c.state()
			if err == nil && !found {
				err = errors.New("its runner is not listed")
			}
			if err != nil {
				log.Printf("node: companion %s: not handed over: %v (it will be reclaimed)", conv, err)
				release = append(release, conv)
				continue
			}
			e.Runtime, e.AdapterBlob = r.c.runner.runtime, state
			e.Companion = companionRuntime(e.Runtime) // as the host lists it (runnerSessionHost.List)
			e.OutSeq, e.InSeq = r.cursor, 0
			entries = append(entries, e)
			log.Printf("node: companion %s: handed over at seq %d", conv, r.cursor)
		}
		slices.SortFunc(entries, func(a, b sessionhost.Hosted) int { return strings.Compare(string(a.Conv), string(b.Conv)) })
		return entries, release
	}
}

// restoreCompanion takes over one companion entry a handover attached: its runtime rebuilds it, and one that exited,
// or that no runtime of this image can keep, is released.
func (n *Node) restoreCompanion(ctx context.Context, host sessionhost.Host, e sessionhost.Hosted, s sessionhost.Stream) bool {
	conv := string(e.Conv)
	err := fmt.Errorf("no companion runtime %q", e.Runtime)
	rs, ok := s.(*runnerHostStream)
	if !ok {
		err = errors.New("not a runner stream")
	} else if restore := companionRestorers[e.Runtime]; restore != nil {
		if health, perr := host.Probe(ctx, e.Ref()); perr == nil && health.Exited {
			err = errors.New("it exited")
		} else {
			err = restore(ctx, n, e, rs)
		}
	}
	if err != nil {
		_ = s.Close()
		n.logf("companion %s: take over failed (%v): released", conv, err)
		retireRunnerRecord(n.dir, conv)
		if rerr := host.Release(ctx, e.Ref(), "take over failed"); rerr != nil {
			n.logf("companion %s: release after a failed take over: %v", conv, rerr)
		}
		return false
	}
	n.logf("companion %s: taken over at seq %d", conv, e.OutSeq)
	return true
}

// adoptRunner rebuilds the runner process of an attached entry for this node process, reading its output after the
// entry's cursor. It owns the runner's name until the runner ends here or is handed off again.
func adoptRunner(e sessionhost.Hosted, s *runnerHostStream) (*runnerProcess, error) {
	conv := string(e.Conv)
	r := &runnerProcess{conv: conv, runtime: e.Runtime}
	if err := runnerSlots.acquireRunnerSlot(context.Background(), conv, r); err != nil {
		return nil, err
	}
	r.cleanup = func() { runnerSlots.release(r) }
	r.attach(s.client, s.meta, e.OutSeq)
	return r, nil
}

// agyCompanionState is the Antigravity companion's adapter state: the instance it registers with on runtime.sock
// (runtime.hello's instance, which marks it the node's own companion) and what it was started with. The companion
// reconnects with that same instance once the next node listens; the next node expects it under that name.
type agyCompanionState struct {
	Schema      string `json:"schema"`
	Instance    string `json:"instance"`
	Socket      string `json:"socket"`
	AgyBin      string `json:"agy_bin"`
	PackageHash string `json:"package_hash,omitempty"`
}

func (s agyCompanionState) encode() ([]byte, error) {
	s.Schema = agyCompanionStateSchema
	return json.Marshal(s)
}

func decodeAgyCompanionState(blob []byte) (agyCompanionState, error) {
	var s agyCompanionState
	if err := json.Unmarshal(blob, &s); err != nil {
		return s, fmt.Errorf("companion state: %w", err)
	}
	if s.Schema != agyCompanionStateSchema {
		return s, fmt.Errorf("companion state schema %q", s.Schema)
	}
	if s.Instance == "" {
		return s, errors.New("companion state names no instance")
	}
	return s, nil
}

// agyCompanion is the Antigravity companion a RuntimeHost supervises, launched by it or taken over from the node
// process before it.
type agyCompanion struct {
	runner   *runnerProcess
	instance string
	mu       sync.Mutex
	bin      agyBinary
	pkgHash  string // the runtime package it runs (builtinAgyPackageHash when this node launched it)
}

func (c *agyCompanion) binPath() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bin.path
}

func (c *agyCompanion) updateBin(bin agyBinary) {
	c.mu.Lock()
	changed := c.bin.path != bin.path
	c.bin = bin
	c.mu.Unlock()
	if !changed || c.runner == nil || !runnerHandoverPossible() {
		return
	}
	if v, ok := liveCompanions.Load(c.runner.conv); ok {
		if err := recordCompanion(v.(*hostedCompanion)); err != nil {
			log.Printf("node: companion %s: handover record: %v", c.runner.conv, err)
		}
	}
}

// pid is the companion process itself (the one that dials runtime.sock), not its runner.
func (c *agyCompanion) pid() int { return c.runner.childPID }

// handedOff: a hot exit gave it to the next node process, which keeps it running.
func (c *agyCompanion) handedOff() bool { return c.runner.handedOff.Load() }

// stop releases the companion: the only way it ends (sessionhost.Host.Release). A term first, a kill after
// agyBridgeStopWait, and the runner's names are reclaimed if it does not end either way. Its record goes last.
func (c *agyCompanion) stop(dataDir string) {
	liveCompanions.Delete(c.runner.conv)
	if c.handedOff() {
		return
	}
	defer retireRunnerRecord(dataDir, c.runner.conv) // a node ending mid-stop leaves it to the next (replaceLeftAgy)
	_ = c.runner.signal(false)
	timer := time.NewTimer(agyBridgeStopWait)
	defer timer.Stop()
	select {
	case <-c.runner.done:
		return
	case <-timer.C:
	}
	_ = c.runner.signal(true)
	timer.Reset(agyBridgeStopWait)
	select {
	case <-c.runner.done:
		return
	case <-timer.C:
	}
	ctx, cancel := context.WithTimeout(context.Background(), reclaimRunnersWait)
	defer cancel()
	if r, err := noderunner.Reclaim(ctx, dataDir, c.runner.conv); err != nil {
		log.Printf("node: companion %s: reclaim: %v (%s)", c.runner.conv, err, r)
	}
}

// supervise registers c, whose runner is under dataDir, as a companion a hot exit hands over, with its adapter state,
// and records it at once for a node killed before its first periodic record (recordRunners).
func (c *agyCompanion) supervise(dataDir, socket string) {
	hc := &hostedCompanion{runner: c.runner, dataDir: dataDir, state: func() ([]byte, error) {
		return agyCompanionState{Instance: c.instance, Socket: socket, AgyBin: c.binPath(), PackageHash: c.pkgHash}.encode()
	}}
	liveCompanions.Store(c.runner.conv, hc)
	if runnerHandoverPossible() {
		if err := recordCompanion(hc); err != nil {
			log.Printf("node: companion %s: handover record: %v", c.runner.conv, err)
		}
	}
}

// newAgyCompanionConv names a companion's runner: short, since the runner's socket path must fit a Unix socket
// address, and new for every launch, so a companion stopping never holds up the next one.
func newAgyCompanionConv() string { return "agyc-" + randHex(4) }

// launchAgyCompanion starts the companion for agyBin as instance in a runner of its own.
func (rh *RuntimeHost) launchAgyCompanion(ctx context.Context, agyBin, instance string) (*agyCompanion, error) {
	cmd, err := agyBridgeCommand(ctx, rh, agyBin, instance)
	if err != nil {
		return nil, err
	}
	r, err := launchHostedProcess(ctx, rh.dataDir, newAgyCompanionConv(), agyCompanionRuntime, noderunner.CommandSpec(cmd))
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	return &agyCompanion{runner: r, instance: instance, bin: statAgy(agyBin), pkgHash: builtinAgyPackageHash()}, nil
}

// expectAgyCompanion readies rh for the companion the generation this node takes over lists, before its bridge runs:
// the companion's instance and process are the node's own from the start, so the companion reconnecting to
// runtime.sock is never mistaken for an external agy runtime, and the bridge waits for the take over instead of
// starting a second one (takeAdoptedAgy). It is a no-op without such a generation.
func (rh *RuntimeHost) expectAgyCompanion() {
	runnerHandover.Lock()
	pending, adopting := runnerHandover.pending, runnerHandover.adopting
	runnerHandover.Unlock()
	if pending == nil || !adopting {
		return
	}
	for _, e := range pending.snap.Companions {
		if e.Runtime != agyCompanionRuntime {
			continue
		}
		state, err := decodeAgyCompanionState(e.AdapterBlob)
		if err != nil {
			continue
		}
		rh.agy().mu.Lock()
		rh.agy().expected = string(e.Conv)
		rh.agy().instance, rh.agy().pid, rh.agy().bin = state.Instance, e.ChildPID, state.AgyBin
		rh.agy().hello = companionHello{}
		rh.agy().mu.Unlock()
		return
	}
}

// takeAdoptedAgy is the companion the node took over for rh (restoreAgyCompanion), waiting while a handover
// generation is being taken over: whether or not it lists a companion, one the bridge launched meanwhile would be a
// runner the generation does not list, which fails its verification. false when there is none: no companion was
// handed over, or the take over did not keep it (its expectation is dropped, and the bridge starts its own).
func (rh *RuntimeHost) takeAdoptedAgy(ctx context.Context) (*agyCompanion, bool) {
	rh.agy().mu.Lock()
	adopted := rh.agy().adopted
	rh.agy().mu.Unlock()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case c := <-adopted:
			return c, true
		default:
		}
		rh.agy().mu.Lock()
		expected := rh.agy().expected
		rh.agy().mu.Unlock()
		runnerHandover.Lock()
		adopting := runnerHandover.adopting
		runnerHandover.Unlock()
		if !adopting {
			select {
			case c := <-adopted:
				return c, true
			default:
			}
			if expected != "" {
				rh.agy().mu.Lock()
				if rh.agy().expected == expected {
					rh.agy().expected, rh.agy().instance, rh.agy().pid, rh.agy().bin = "", "", 0, ""
				}
				rh.agy().mu.Unlock()
			}
			return nil, false
		}
		select {
		case c := <-adopted:
			return c, true
		case <-ctx.Done():
			return nil, false
		case <-tick.C:
		}
	}
}

// restoreAgyCompanion takes over the Antigravity companion for n's runtime host: its bridge supervises it from then on
// under the same instance. A node without a bridge to hand it to releases it.
func restoreAgyCompanion(_ context.Context, n *Node, e sessionhost.Hosted, s *runnerHostStream) error {
	state, err := decodeAgyCompanionState(e.AdapterBlob)
	if err != nil {
		return err
	}
	rh := n.runtimeHost
	if rh == nil || !rh.autoCompanions {
		return errors.New("no Antigravity bridge on this node")
	}
	// Under the bridge's lock: a bridge that stops meanwhile finds it in adopted and hands it on or releases it.
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	if rh.agy().adopted == nil {
		return errors.New("the Antigravity bridge is not running")
	}
	if len(rh.agy().adopted) > 0 {
		return errors.New("a companion was taken over already")
	}
	r, err := adoptRunner(e, s)
	if err != nil {
		return err
	}
	rh.agy().adopted <- &agyCompanion{runner: r, instance: state.Instance, bin: statAgy(state.AgyBin), pkgHash: state.PackageHash}
	return nil
}

// externalAdapterState is a runner-hosted external adapter conversation's adapter state: the adapter protocol it
// speaks, the target it runs and that target's revision when it started, and the conversation's handover record
// (runnerRecord, as for Claude: the adapter speaks Claude's stream-json).
type externalAdapterState struct {
	Schema   string          `json:"schema"`
	Protocol int             `json:"protocol"`
	Adapter  string          `json:"adapter_id"`
	Target   string          `json:"target_id"`
	Revision string          `json:"revision"`
	Record   json.RawMessage `json:"record"`
}

// externalAdapterTarget is what an external adapter conversation was started on (externalAdapterState without the
// record).
type externalAdapterTarget struct {
	protocol                  int
	adapter, target, revision string
}

// externalTargets are the external adapter conversations this process runs in runners, by conversation.
var externalTargets sync.Map // string -> externalAdapterTarget

func encodeExternalAdapterState(t externalAdapterTarget, record []byte) ([]byte, error) {
	return json.Marshal(externalAdapterState{Schema: externalAdapterStateSchema, Protocol: t.protocol, Adapter: t.adapter,
		Target: t.target, Revision: t.revision, Record: record})
}

// decodeExternalAdapterState reads the state of an external adapter conversation and checks that this image can speak
// to it: the same adapter protocol, and a record bound to the launcher identity its adapter and target reserve.
func decodeExternalAdapterState(blob []byte) (externalAdapterTarget, []byte, error) {
	var s externalAdapterState
	if err := json.Unmarshal(blob, &s); err != nil {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter state: %w", err)
	}
	if s.Schema != externalAdapterStateSchema {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter state schema %q", s.Schema)
	}
	if s.Protocol != proto.ExternalAdapterProtocol {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter protocol %d, this node speaks %d", s.Protocol, proto.ExternalAdapterProtocol)
	}
	if s.Adapter == "" || s.Target == "" {
		return externalAdapterTarget{}, nil, errors.New("external adapter state names no target")
	}
	var rec runnerRecord
	if err := json.Unmarshal(s.Record, &rec); err != nil {
		return externalAdapterTarget{}, nil, fmt.Errorf("external adapter record: %w", err)
	}
	if rec.Launcher != proto.ExternalLauncherName(s.Adapter, s.Target) {
		return externalAdapterTarget{}, nil, errors.New("external adapter record names another launcher")
	}
	return externalAdapterTarget{protocol: s.Protocol, adapter: s.Adapter, target: s.Target, revision: s.Revision}, s.Record, nil
}

// externalRunner hands an external adapter conversation over: as a Claude conversation (claudeRunner), its record
// wrapped in the adapter's protocol version, target and revision.
type externalRunner struct{}

func (externalRunner) handOff(dataDir string, p *assistantProc, cursor uint64, gp runnerLeases) ([]byte, error) {
	v, ok := externalTargets.Load(p.id)
	if !ok {
		return nil, errors.New("no external adapter target recorded")
	}
	record, err := claudeRunner{}.handOff(dataDir, p, cursor, gp)
	if err != nil {
		return nil, err
	}
	return encodeExternalAdapterState(v.(externalAdapterTarget), record)
}

func (externalRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*assistantProc, error) {
	target, record, err := decodeExternalAdapterState(entry.AdapterBlob)
	if err != nil {
		return nil, err
	}
	if entry.Runtime != externalRuntime(target.adapter) {
		return nil, errors.New("external adapter state names another adapter")
	}
	inner := entry
	inner.AdapterBlob = record
	p, err := claudeRunner{}.restore(ctx, n, inner, s)
	if err != nil {
		return nil, err
	}
	externalTargets.Store(p.id, target)
	return p, nil
}
