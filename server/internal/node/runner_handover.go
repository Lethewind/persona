package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// Runner handover across node processes (docs/operations/node-update.md "Runner adoption"). Every headless
// conversation runs in a detached runner process owned by the session host: a resident node that execs into an
// update hands those runners to the next image instead of stopping them, and the next image takes them over, both
// through the one handover state machine (sessionhost/handover: Freeze, Snapshot, Spawn, Reattach & Verify, then
// Commit or Rollback) over the stdio session host (runnerSessionHost), with a runtime adapter per runtime
// (runnerRuntime) for what the host does not know:
//
//   - A hot update's exit (ArmRunnerHandover, then assistantKeeper.stopAll) runs Coordinator.Run: the snapshot stage
//     stops reading each runner at an exact applied cursor (runnerProcess.handOff) and writes generation N+1
//     (persona.handover/v2, run/handover); the spawn stage is the exit itself. Nothing is stopped.
//   - A starting resident (AdoptOrReclaimRunners) keeps the sessions of the generation no node took over yet,
//     reclaims every other name (noderunner.ReclaimAllExcept), and the first connection's Node takes the generation
//     over (installRunnerAdoptions): Resume when this image is the update's target, TakeBack otherwise. Each attached
//     session is rebuilt by its runtime: the gate socket answers again at the same path, its addresses are restored,
//     output resumes after the cursor and input goes on numbered above what the runner already wrote.
//   - Every runner-hosted conversation this process owns also has a v1 handover record, refreshed at most once a second
//     while it changes (recordRunners). A node killed outright (a crash, the update watchdog rolling back an image that
//     never confirmed) leaves no generation; the restarted image makes one of the records whose runner still runs
//     (importLegacyRunnerRecords, the one transitional entry), re-reading at most about a second of output.
//   - A hot update's transaction is bound to its runner inventory (update.json): runners_before, runners_reattached, and
//     node.update.confirm refused until the handover is complete (runnerHandoverConfirmable). The handover's own
//     report is handoverReport.
//
// The exit handover is gated only by the real platform capability (handoverPlatformSupported) and the Windows
// breakaway fail-closed check (runnerBreakaway); there is no local on/off switch. When the gate is closed the
// startup sweep still reclaims every runner as before and the node announces no session-host capability, so the hub
// keeps the legacy deployment.

// runnerHandoverWithin bounds how long a hot exit waits for the line readers to finish the lines they hold.
var runnerHandoverWithin = 3 * time.Second

// runnerRecordEvery is how often a changed handover record is written.
var runnerRecordEvery = time.Second

// runnerAdoptWithin bounds re-dialing all adopted runners when the first connection's Node starts.
var runnerAdoptWithin = 15 * time.Second

func runnerHandoverDir(dataDir string) string {
	return filepath.Join(dataDir, "run", "runner-handover")
}

func runnerRecordPath(dataDir, conv string) string {
	return filepath.Join(runnerHandoverDir(dataDir), conv+".json")
}

// runnerRecord is what one node process leaves the next about one runner-hosted conversation. It holds no message
// text except the answer being generated (partial, sent to the hub again on adoption) and no credentials: gate leases
// are keys of local proxy addresses the CLI already holds in its environment.
type runnerRecord struct {
	Conv        string `json:"conv"`
	RunnerPID   int    `json:"runner_pid"`
	RunnerStart string `json:"runner_start"`
	// LastSeq is the last runner sequence the recording process applied; the next one replays from after it.
	LastSeq         uint64                        `json:"last_seq"`
	Launcher        string                        `json:"launcher"`
	Cwd             string                        `json:"cwd"`
	Born            time.Time                     `json:"born"`
	LastActive      time.Time                     `json:"last_active"`
	ParentTextAt    time.Time                     `json:"parent_text_at,omitzero"`
	Mode            string                        `json:"mode,omitempty"`
	Effort          string                        `json:"effort,omitempty"`
	Model           modelExecution                `json:"model"`
	Fingerprint     string                        `json:"fingerprint,omitempty"`
	ProcKey         string                        `json:"proc_key,omitempty"`
	SupervisionRole assistantwire.SupervisionRole `json:"supervision_role,omitempty"`
	Instructions    string                        `json:"instructions,omitempty"`
	CatalogDigest   string                        `json:"catalog_digest,omitempty"`
	CanBypass       bool                          `json:"can_bypass,omitempty"`
	Busy            bool                          `json:"busy,omitempty"`
	FinalMessage    bool                          `json:"final_message,omitempty"`
	Context         int                           `json:"context,omitempty"`
	CompactIdleAt   int                           `json:"compact_idle_at,omitempty"`
	DeclaredWindow  int                           `json:"declared_window,omitempty"`
	Tasks           []string                      `json:"tasks,omitempty"`
	TasksObserved   bool                          `json:"tasks_observed,omitempty"`
	PersonaMCPOnly  bool                          `json:"persona_mcp_only,omitempty"`
	CodexRoutine    string                        `json:"codex_routine,omitempty"`
	WritePolicy     proto.AssistantWriteBoundary  `json:"write_policy,omitzero"`
	Categories      string                        `json:"categories,omitempty"`
	CategoriesSet   bool                          `json:"categories_known,omitempty"`
	Guest           bool                          `json:"guest,omitempty"`
	Origin          string                        `json:"origin,omitempty"`
	Endpoint        string                        `json:"endpoint,omitempty"`
	ClaudeVersion   string                        `json:"claude_version,omitempty"`
	ReplyModel      string                        `json:"reply_model,omitempty"`
	Partial         string                        `json:"partial,omitempty"`
	InitSeen        bool                          `json:"init_seen,omitempty"`
	Lifecycle       bool                          `json:"lifecycle,omitempty"`
	TUI             bool                          `json:"tui,omitempty"`
	CacheBase       string                        `json:"cache_base,omitempty"`
	Gate            bool                          `json:"gate,omitempty"`
	Leases          []runnerGateLease             `json:"leases,omitempty"`
}

// runnerRecords serializes record writes and removals in this process, and remembers what was last written.
// It is the process-long RecordStore for runner handover records. The startup handover entrypoints run before
// a Node/Resident kernel is attached and are reached from the node process entry, so this remains a package
// singleton like the other process-lifecycle handover tables; tests reset it with Clear. W6-5 removed the
// transitional resident.Handle slot and the unused processHotUpgrade injection container around it.
var runnerRecords = resident.NewRecordStore()

// writeRunnerRecord writes rec unless it is what was written last, or still (when given) says it no longer holds.
func writeRunnerRecord(dataDir string, rec runnerRecord, still func() bool) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return runnerRecords.Write(string(rec.Conv), runnerRecordPath(dataDir, rec.Conv), data, still)
}

// retireRunnerRecord removes conv's record, a conversation's or a companion's: its runner ended in this process.
func retireRunnerRecord(dataDir, conv string) {
	runnerRecords.Retire([]string{conv, companionRecordKey(conv)}, func() {
		_ = os.Remove(runnerRecordPath(dataDir, conv))
		_ = os.Remove(companionRecordPath(dataDir, conv))
	})
}

// handoverPlatformSupported says this platform hands sessions over at an update's exit: in place at the exec
// (ResidentHandoverSupported, Unix) or through the supervisor's restart of the new program (SpawnHandoverSupported,
// Windows). A variable so tests can stand for a platform with neither.
var handoverPlatformSupported = ResidentHandoverSupported || SpawnHandoverSupported

// runnerBreakaway fails closed where a runner would not outlive this process's supervisor: a Windows Job Object
// whose limits forbid breakaway would end every runner with the node (osproc.CheckRunnerBreakaway; nil elsewhere). A
// process never changes job, so it is checked once. A variable so tests can stand for an outdated supervisor.
var runnerBreakaway = sync.OnceValue(osproc.CheckRunnerBreakaway)

// runnerHandoverPossible reports whether this process hands runner-hosted conversations over on a hot exit. It is
// the one gate of the exit handover: the update commit (announcesHotUpdate), the capability that tells the hub
// (session_host_v1), the exit itself (ArmRunnerHandover) and the startup adoption all read it. The platform must
// hand sessions over at the exit and the supervisor must let runners break away from its job (fail-closed).
func runnerHandoverPossible() bool {
	return handoverPlatformSupported && runnerBreakaway() == nil
}

// The resident's handover state for this process: armed by the nodecmd worker right before a hot exit, the data
// directory set at startup, the update transaction a starting image runs under, the generation waiting for the first
// connection's Node and the report of the handover it took its sessions over from.
type runnerHandoverState struct {
	sync.Mutex
	dataDir  string
	armed    bool
	armedID  string
	frozen   bool           // a hot exit's handover holds admission (runnerHooks.Freeze): no periodic record is written
	tx       *runnerTx      // the committed update this image reports handover counts for (nil: none)
	pending  *runnerPending // the generation the first Node takes over (nil: none)
	adopting bool           // a generation was found and the first Node has not taken it over yet
	report   *sessionhost.Report
	exitStop func() // ends the hot exit's state machine still waiting in its spawn stage (nil: none)
}

var runnerHandover = runnerHandoverState{}

// stopRunnerExit ends the hot exit's handover state machine this process left waiting in its spawn stage, and waits
// until it returned. A real exit never gets here (the process is replaced); a process that goes on as another node,
// as one test process does, must not have it roll back what the next node took over, or thaw its admission later.
func stopRunnerExit() {
	runnerHandover.Lock()
	stop := runnerHandover.exitStop
	runnerHandover.exitStop = nil
	runnerHandover.Unlock()
	if stop != nil {
		stop()
	}
}

// runnerPending is the generation a starting image found for the first Node: resume when this image is the target of
// the update that wrote it (a failure then leaves it for the image the update watchdog restores), take back otherwise.
type runnerPending struct {
	snap   sessionhost.Snapshot
	resume bool
}

// runnerHandoverStoreDir is the handover store (persona.handover/v2 generations) under dataDir.
func runnerHandoverStoreDir(dataDir string) string {
	return filepath.Join(dataDir, "run", "handover")
}

// runnerTx is a hot update's transaction bound to its runner inventory (update.json). Runners holds every conversation
// the old image counted (at commit, and any it handed over later); Outcomes says what became of each at its exit:
// "handed_over", "finished" (its CLI ended before the exit: accounted for) or "stopped" (it was cut). Adopted is
// filled in by the new image from its handover report: the conversations it took over or that finished with evidence.
// It is node.info's runners_before and runners_reattached until the hub reads the handover report itself.
type runnerTx struct {
	ID       string            `json:"id"`
	Target   string            `json:"target"`
	From     string            `json:"from,omitempty"`
	Runners  []string          `json:"runners"`
	Outcomes map[string]string `json:"outcomes,omitempty"`
	Exited   bool              `json:"exited,omitempty"`
	adopted  map[string]bool
	done     bool
}

func runnerTxPath(dataDir string) string {
	return filepath.Join(runnerHandoverDir(dataDir), "update.json")
}

func readRunnerTx(dataDir string) (*runnerTx, error) {
	b, err := os.ReadFile(runnerTxPath(dataDir))
	if err != nil {
		return nil, err
	}
	var tx runnerTx
	if err := json.Unmarshal(b, &tx); err != nil {
		return nil, err
	}
	return &tx, nil
}

func writeRunnerTx(dataDir string, tx *runnerTx) error {
	b, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	return resident.WritePrivateFile(runnerTxPath(dataDir), b)
}

// recordHotCommit binds the committed update id (target version, from version) to the runner inventory at commit.
func recordHotCommit(dataDir, id, target, from string) error {
	if id == "" {
		return errors.New("runner handover: no update id")
	}
	return writeRunnerTx(dataDir, &runnerTx{ID: id, Target: target, From: from, Runners: handoverInventory()})
}

// ArmRunnerHandover makes the resident's coming exit a hot one: the keeper hands runner-hosted conversations to the
// next image instead of stopping them. updateID is the committed update ("" for a deployment restart). Nothing happens
// when the exit handover gate is closed (runnerHandoverPossible).
func ArmRunnerHandover(updateID string) {
	if !runnerHandoverPossible() {
		return
	}
	runnerHandover.Lock()
	runnerHandover.armed, runnerHandover.armedID = true, updateID
	runnerHandover.Unlock()
}

func runnerHandoverArmed() (bool, string, string) {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	return runnerHandover.armed, runnerHandover.armedID, runnerHandover.dataDir
}

// runnerExitWait bounds how long a hot exit's handover waits in its spawn stage. The process is replaced (exec) or
// ends right after the keeper returns, so the wait normally never ends; it ends only for a process that went on,
// which then takes its sessions back from the same snapshot (handover.Coordinator's rollback).
var runnerExitWait = 10 * time.Minute

func runnerExit(dataDir string) *sessionexec.ExitHost {
	return sessionexec.NewExitHost(runnerSessionHost{dataDir: dataDir}, runnerInputs, handOffCompanions, log.Printf)
}

// runRunnerExit returns at Spawn (the durable snapshot owns the readers)
// or before Spawn on failure (reclaim every detached runner).
func runRunnerExit(dataDir, updateID string, host *sessionexec.ExitHost, hosts []sessionhost.Host, outcomes map[string]string) {
	hooks := &runnerHooks{spawned: make(chan struct{})}
	version, _ := residentVersion.Load().(string)
	c, err := handover.New(handover.NewStore(runnerHandoverStoreDir(dataDir)), hosts, hooks, hooks,
		handover.WithInstance(version),
		handover.WithLimit(sessionhost.StageSnapshot, runnerHandoverWithin+5*time.Second),
		handover.WithLimit(sessionhost.StageSpawn, runnerExitWait))
	if err != nil {
		log.Printf("node: runner handover: %v (conversations stopped)", err)
		return
	}
	runCtx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		report, attached, err := c.Run(runCtx, sessionhost.UpdateID(updateID))
		for _, a := range attached {
			_ = a.Stream.Close() // this process ends: the sessions it took back keep running for the next one
		}
		if err != nil && !hooks.replaced.Load() {
			log.Printf("node: runner handover generation %d: %s at %s: %v", report.Generation, report.Outcome, report.FailedStage, err)
		}
	}()
	stopRunnerExit() // a previous exit of this process, if any, is over
	runnerHandover.Lock()
	runnerHandover.exitStop = func() {
		hooks.replaced.Store(true)
		cancel()
		<-ended
	}
	runnerHandover.Unlock()
	written := false
	select {
	case <-hooks.spawned:
		written = true
	case <-ended:
	}
	released := host.Result(written, outcomes)
	for _, conv := range released {
		rctx, cancel := context.WithTimeout(context.Background(), runnerHandoverWithin+reclaimRunnersWait)
		if r, err := noderunner.Reclaim(rctx, dataDir, conv); err != nil {
			log.Printf("node: runner conv=%s: reclaim after a failed handover: %v (%s)", short(conv), err, r)
		}
		cancel()
		retireRunnerRecord(dataDir, conv)
	}
	recordExitOutcomes(dataDir, updateID, outcomes)
}

// recordExitOutcomes adds what became of each conversation at the exit to the update transaction.
func recordExitOutcomes(dataDir, updateID string, outcomes map[string]string) {
	if updateID == "" {
		return
	}
	tx, err := readRunnerTx(dataDir)
	if err != nil || tx.ID != updateID {
		tx = &runnerTx{ID: updateID}
	}
	if tx.Outcomes == nil {
		tx.Outcomes = map[string]string{}
	}
	for conv, outcome := range outcomes {
		if !slices.Contains(tx.Runners, conv) {
			if outcome != "handed_over" {
				continue // never counted: a conversation that ended after commit without being handed over
			}
			tx.Runners = append(tx.Runners, conv)
		}
		tx.Outcomes[conv] = outcome
	}
	for _, conv := range tx.Runners {
		if _, ok := tx.Outcomes[conv]; !ok {
			tx.Outcomes[conv] = "finished" // counted at commit, ended before the exit
		}
	}
	slices.Sort(tx.Runners)
	tx.Exited = true
	if err := writeRunnerTx(dataDir, tx); err != nil {
		log.Printf("node: runner handover transaction: %v", err)
	}
}

// runnerHooks are a node process's handover.Spawner and handover.Locker. At a hot exit (handOffRunners) the freeze
// stops the periodic records, Spawn reports that the state machine reached the exit and waits for the process to be
// replaced, and Rollback only logs: the process that went on takes its sessions back itself. Once another node took
// over in this same process (stopRunnerExit), the exit's state machine is cancelled and its hooks touch nothing: no
// log, no thaw of an admission that is no longer theirs. A starting node (installRunnerAdoptions) spawns nothing and
// freezes nothing, since nothing else runs yet; its Rollback leaves the generation for the image the update watchdog
// restores, while this one refuses node.update.confirm.
type runnerHooks struct {
	once     sync.Once
	spawned  chan struct{} // nil: a starting node
	replaced atomic.Bool   // the exit's state machine was cancelled because another node took over
}

func (h *runnerHooks) Spawn(ctx context.Context, _ sessionhost.Snapshot) error {
	if h.spawned == nil {
		return errors.New("a starting node spawns no other")
	}
	h.once.Do(func() { close(h.spawned) })
	<-ctx.Done()
	return ctx.Err()
}

func (h *runnerHooks) Rollback(_ context.Context, snap sessionhost.Snapshot, report sessionhost.Report) error {
	if h.replaced.Load() {
		return nil
	}
	log.Printf("node: runner handover generation %d rolled back at %s: %s", snap.Generation, report.FailedStage, report.Cause)
	return nil
}

func (h *runnerHooks) Freeze(context.Context) error {
	if h.spawned != nil {
		runnerHandover.Lock()
		runnerHandover.frozen = true
		runnerHandover.Unlock()
	}
	return nil
}

func (h *runnerHooks) Thaw() {
	if h.spawned != nil && !h.replaced.Load() {
		runnerHandover.Lock()
		runnerHandover.frozen = false
		runnerHandover.Unlock()
	}
}

// runnerSessionHost is the stdio session host (sessionhost.KindStdio) over the runners under a data directory: every
// fact it reports comes from the runners' own records (noderunner.List, Probe), never from this process's memory, so a
// node that just started sees what the one before it left.
type runnerSessionHost struct {
	dataDir string
}

var (
	_ sessionhost.Host   = runnerSessionHost{}
	_ sessionhost.Host   = (*sessionexec.ExitHost)(nil)
	_ sessionhost.Stream = (*runnerHostStream)(nil)
)

func (h runnerSessionHost) Kind() sessionhost.Kind { return sessionhost.KindStdio }

// Launch starts spec's command in a runner of its own and leaves it running without a controller. The conversations
// this node runs are launched by their runtime (prepareRunnerProcess), which keeps the controller.
func (h runnerSessionHost) Launch(ctx context.Context, spec sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	binary, err := os.Executable()
	if err != nil {
		return sessionhost.Ref{}, err
	}
	prepared, err := noderunner.Prepare(ctx, binary, h.dataDir, filepath.Join(h.dataDir, "logs"), string(spec.Conv), runnerproto.Resources{})
	if err != nil {
		return sessionhost.Ref{}, err
	}
	c, _, err := prepared.Launch(ctx, runnerproto.Child{Argv: spec.Argv, Env: spec.Env, Cwd: spec.Dir, Runtime: spec.Runtime})
	if err != nil {
		return sessionhost.Ref{}, err
	}
	_ = c.Close()
	return sessionhost.Ref{Conv: spec.Conv, Impl: sessionhost.ImplNodeRunner}, nil
}

// List is every session the runners hold, each with its role from the runtime its runner recorded: a runner whose
// runtime is a companion's (companionRuntime) is a companion entry. The role is part of an entry's identity in the
// handover's verification, so it must come from the same host fact on both sides of a handover: the snapshot a hot exit
// writes and the list the node that takes it over checks against it.
func (h runnerSessionHost) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	listed, err := noderunner.List(ctx, h.dataDir)
	for i := range listed {
		listed[i].Companion = companionRuntime(listed[i].Runtime)
	}
	return listed, err
}

func (h runnerSessionHost) Attach(ctx context.Context, ref sessionhost.Ref, cursor sessionhost.Cursor) (sessionhost.Stream, error) {
	c, meta, err := noderunner.Attach(ctx, h.dataDir, string(ref.Conv), cursor.OutSeq)
	if err != nil {
		return nil, err
	}
	return &runnerHostStream{client: c, meta: meta}, nil
}

// Detach has nothing to let go of: a stream this host attached ends with its Close, and the runner goes on.
func (h runnerSessionHost) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}

func (h runnerSessionHost) Probe(ctx context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	return noderunner.Probe(ctx, h.dataDir, string(ref.Conv))
}

func (h runnerSessionHost) Release(ctx context.Context, ref sessionhost.Ref, _ string) error {
	_, err := noderunner.Reclaim(ctx, h.dataDir, string(ref.Conv))
	return err
}

// runnerHostStream is one attached runner as a sessionhost.Stream; a node that takes the session over reads its client
// directly (runnerRuntime.restore).
type runnerHostStream struct {
	client *noderunner.Client
	meta   runnerproto.Metadata
}

func (s *runnerHostStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	for {
		if err := ctx.Err(); err != nil {
			return sessionhost.Frame{}, err
		}
		e, err := s.client.Next()
		if err != nil {
			return sessionhost.Frame{}, err
		}
		switch e.Type {
		case runnerproto.EventOutput:
			return sessionhost.Frame{Seq: e.Seq, Data: e.Data}, nil
		case runnerproto.EventExit:
			return sessionhost.Frame{Seq: e.Seq, Ended: true}, nil
		case runnerproto.EventError:
			return sessionhost.Frame{}, errors.New("runner protocol failed")
		}
	}
}

func (s *runnerHostStream) Write(_ context.Context, in sessionhost.Input) error {
	return s.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Seq: in.Seq, Data: in.Data})
}

func (s *runnerHostStream) Close() error { return s.client.Close() }

// legacyRunnerRecord is one v1 handover record a starting image found, as read and as decoded.
type legacyRunnerRecord struct {
	rec runnerRecord
	raw []byte
}

// readRunnerRecords reads every v1 handover record under dataDir, removing the unreadable ones and temporary files.
func readRunnerRecords(dataDir string, logf func(string, ...any)) map[string]legacyRunnerRecord {
	out := map[string]legacyRunnerRecord{}
	entries, _ := os.ReadDir(runnerHandoverDir(dataDir))
	for _, e := range entries {
		conv, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.Name() == "update.json" || strings.HasPrefix(e.Name(), ".") {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				_ = os.Remove(filepath.Join(runnerHandoverDir(dataDir), e.Name()))
			}
			continue
		}
		path := runnerRecordPath(dataDir, conv)
		var rec runnerRecord
		b, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err == nil && rec.Conv != conv {
			err = errors.New("record names another conversation")
		}
		if err != nil {
			logf("runner conv=%s: unreadable handover record dropped: %v", short(conv), err)
			_ = os.Remove(path)
			continue
		}
		out[conv] = legacyRunnerRecord{rec: rec, raw: b}
	}
	return out
}

// AdoptOrReclaimRunners runs once when a resident node starts, before it serves anything and while it owns no runner
// (nodecmd runResident). When the exit handover gate is open, the generation an earlier node process handed over
// (or, without one, the generation importLegacyRunnerRecords makes of its records) is kept for the first connection's
// Node to take over; everything else under the runner directory is reclaimed as before (#19899). When the gate is
// closed (a platform without exit handover or a supervisor that forbids breakaway), every runner is reclaimed, every
// record dropped and any generation left closed. version is this image's: a hot update's transaction is resumed and
// reported only by the image it targeted.
func AdoptOrReclaimRunners(ctx context.Context, version string, logf func(string, ...any)) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	adoptOrReclaimRunnersIn(ctx, identity.DataDir(home), version, logf)
}

func adoptOrReclaimRunnersIn(ctx context.Context, dataDir, version string, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, reclaimRunnersWait)
	defer cancel()
	stopRunnerExit()
	runnerHandover.Lock()
	runnerHandover.dataDir = dataDir
	runnerHandover.armed, runnerHandover.armedID, runnerHandover.frozen = false, "", false
	runnerHandover.tx, runnerHandover.pending, runnerHandover.adopting, runnerHandover.report = nil, nil, false, nil
	runnerHandover.Unlock()
	possible := runnerHandoverPossible()
	var tx *runnerTx
	if t, err := readRunnerTx(dataDir); err == nil {
		if possible && t.Target == version && version != "" {
			tx = t
			tx.adopted = map[string]bool{}
		} else {
			_ = os.Remove(runnerTxPath(dataDir)) // rolled back, or an update for another version: nothing to report
		}
	}
	store := handover.NewStore(runnerHandoverStoreDir(dataDir))
	records := readRunnerRecords(dataDir, logf)
	companions := readCompanionRecords(dataDir, logf)
	var pending *runnerPending
	if possible {
		pending = pendingRunnerHandover(ctx, store, dataDir, version, tx, records, companions, logf)
	} else {
		closeRunnerHandover(store, logf)
	}
	keep := map[string]bool{}
	if pending != nil {
		for _, e := range append(slices.Clone(pending.snap.Entries), pending.snap.Companions...) {
			keep[string(e.Conv)] = true
		}
	}
	for conv := range records {
		if !keep[conv] {
			_ = os.Remove(runnerRecordPath(dataDir, conv))
		}
	}
	for conv := range companions {
		if !keep[conv] {
			_ = os.Remove(companionRecordPath(dataDir, conv))
		}
	}
	found, err := noderunner.ReclaimAllExcept(ctx, dataDir, keep)
	for conv, r := range found {
		logf("runner conv=%s: reclaimed at startup (%s)", short(conv), r)
	}
	if err != nil {
		logf("runner reclaim at startup: %v", err)
	}
	runnerHandover.Lock()
	runnerHandover.tx = tx
	runnerHandover.pending = pending
	runnerHandover.adopting = pending != nil
	if tx != nil && pending == nil {
		tx.done = true
	}
	runnerHandover.Unlock()
	if pending != nil {
		logf("runner handover: generation %d, %d conversation(s) to take over", pending.snap.Generation, len(keep))
	}
}

// pendingRunnerHandover is the generation the first Node takes over: the one an earlier process wrote and no node
// took over yet (current is one above committed), or else the one importLegacyRunnerRecords makes of the records.
func pendingRunnerHandover(ctx context.Context, store handover.Store, dataDir, version string, tx *runnerTx, records map[string]legacyRunnerRecord, companions map[string]companionRecord, logf func(string, ...any)) *runnerPending {
	committed, err := store.Committed()
	if err != nil {
		logf("runner handover: %v (every runner reclaimed)", err)
		return nil
	}
	if current, err := store.CurrentGeneration(); err == nil && current == committed+1 {
		snap, err := store.Current()
		if err == nil {
			return &runnerPending{snap: snap, resume: tx != nil}
		}
		logf("runner handover: generation %d unreadable (%v); the handover records are used instead", current, err)
	}
	return importLegacyRunnerRecords(ctx, store, committed, dataDir, version, tx, records, companions, logf)
}

// importLegacyRunnerRecords is the entry from the periodic handover records into the state machine: a node that
// crashed or was killed (no hot exit wrote a generation), or an image that predates v2 snapshots, left only its
// records. Each conversation record whose exact runner still runs becomes an entry of the next generation, its record
// as the Claude runtime's adapter state, and each companion record whose exact runner still runs a companion entry,
// its adapter state as recorded (companionRecord); the others are dropped. Without the companions here a node killed
// outright would reclaim the companion its predecessor left running, which its runner kept alive for it.
func importLegacyRunnerRecords(ctx context.Context, store handover.Store, committed uint64, dataDir, version string, tx *runnerTx, records map[string]legacyRunnerRecord, companions map[string]companionRecord, logf func(string, ...any)) *runnerPending {
	var entries []sessionhost.Hosted
	for _, conv := range slices.Sorted(maps.Keys(records)) {
		r := records[conv]
		meta, err := noderunner.Locate(ctx, dataDir, conv, r.rec.RunnerPID, r.rec.RunnerStart)
		if err != nil {
			logf("runner conv=%s: handover record names no live runner (%v): reclaimed", short(conv), err)
			continue
		}
		entries = append(entries, sessionhost.Hosted{
			Conv: sessionhost.ConvID(conv), Runtime: runnerRuntimeClaude, HostImpl: sessionhost.ImplNodeRunner,
			HostPID: meta.PID, HostStart: meta.StartTime, ChildPID: meta.ChildPID, ChildStart: meta.ChildStartTime,
			OutSeq: r.rec.LastSeq, Phase: sessionhost.PhaseRunning, AdapterBlob: r.raw,
		})
	}
	var companionEntries []sessionhost.Hosted
	for _, conv := range slices.Sorted(maps.Keys(companions)) {
		if _, taken := records[conv]; taken {
			continue // a conversation's name: never both
		}
		c := companions[conv]
		meta, err := noderunner.Locate(ctx, dataDir, conv, c.RunnerPID, c.RunnerStart)
		if err != nil {
			logf("companion %s: handover record names no live runner (%v): reclaimed", conv, err)
			continue
		}
		if meta.Runtime != c.Runtime {
			logf("companion %s: its runner runs %q, the record names %q: reclaimed", conv, meta.Runtime, c.Runtime)
			continue
		}
		companionEntries = append(companionEntries, sessionhost.Hosted{
			Conv: sessionhost.ConvID(conv), Runtime: c.Runtime, HostImpl: sessionhost.ImplNodeRunner,
			HostPID: meta.PID, HostStart: meta.StartTime, ChildPID: meta.ChildPID, ChildStart: meta.ChildStartTime,
			OutSeq: c.LastSeq, Phase: sessionhost.PhaseRunning, Companion: true, AdapterBlob: c.State,
		})
	}
	if len(entries) == 0 && len(companionEntries) == 0 {
		return nil
	}
	snap := sessionhost.Snapshot{Generation: committed + 1, FromInstance: version, CreatedAt: time.Now(), Entries: entries, Companions: companionEntries}
	if tx != nil {
		snap.Update = sessionhost.UpdateID(tx.ID)
	}
	snap, err := store.Write(snap)
	if err != nil {
		logf("runner handover: write generation %d from the handover records: %v (every runner reclaimed)", committed+1, err)
		return nil
	}
	return &runnerPending{snap: snap, resume: tx != nil}
}

// closeRunnerHandover records a generation nobody will take over as done with: its sessions are reclaimed.
func closeRunnerHandover(store handover.Store, logf func(string, ...any)) {
	committed, err := store.Committed()
	if err != nil {
		return
	}
	if current, err := store.CurrentGeneration(); err == nil && current > committed {
		if err := store.Commit(current); err != nil {
			logf("runner handover: close generation %d: %v", current, err)
		}
	}
}

type runnerAdoption struct {
	dir, version string
	logf         func(string, ...any)
	restore      func(context.Context, sessionhost.Host, sessionhost.Hosted, sessionhost.Stream) bool
	hosts        func(sessionhost.Host, sessionhost.Snapshot) []sessionhost.Host
}

// install takes over, for n, the generation the starting image kept, once, through the handover state
// machine: Resume when this image is the update's target, TakeBack otherwise. Every session it attached is rebuilt by
// its runtime (runnerRuntime.restore) and put in the keeper for keeper.adopt; one that finished with evidence is
// rebuilt too when its runner still answers, so the end of its answer is replayed, and released otherwise. A failed
// Resume leaves the generation for the image the update watchdog restores (confirmation is refused meanwhile); a
// failed TakeBack is final (salvageRunnerHandover). Only a resident Node calls it, at the start of Serve.
func (n runnerAdoption) install() {
	runnerHandover.Lock()
	pending := runnerHandover.pending
	runnerHandover.pending = nil
	runnerHandover.Unlock()
	if pending == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runnerAdoptWithin)
	defer cancel()
	host := runnerSessionHost{dataDir: n.dir}
	store := handover.NewStore(runnerHandoverStoreDir(n.dir))
	hooks := &runnerHooks{}
	snap := pending.snap
	report := sessionhost.Report{Update: snap.Update, Generation: snap.Generation, Outcome: sessionhost.OutcomeRefused}
	opts := []handover.Option{handover.WithInstance(n.version)}
	if verify := handover.VerifyFaultHook(); verify != nil { // fault injection for drills and tests; nil unless the explicit env is set
		opts = append(opts, handover.WithVerify(verify))
	}
	var attached []sessionhost.Attached
	c, err := handover.New(store, n.hosts(host, snap), hooks, hooks, opts...)
	if err == nil {
		if pending.resume {
			report, attached, err = c.Resume(ctx, snap.Generation)
		} else {
			report, attached, err = c.TakeBack(ctx, snap.Generation)
			if err != nil {
				report, attached, snap, err = n.salvageRunnerHandover(ctx, c, store, host, snap, report, err)
			}
		}
	}
	accounted := map[string]bool{}
	if err != nil {
		n.logf("runner handover: generation %d not taken over (%s at %s): %v", snap.Generation, report.Outcome, report.FailedStage, err)
	} else {
		held := map[sessionhost.ConvID]bool{}
		var lost []string
		for _, a := range attached {
			held[a.Entry.Conv] = true
			if isPTYEntry(a.Entry) { // a herdr pane: verified alive, and herdr keeps it; nothing to rebuild
				_ = a.Stream.Close()
				accounted[string(a.Entry.Conv)] = true
				continue
			}
			if n.restore(ctx, host, a.Entry, a.Stream) {
				accounted[runnerEntrySession(a.Entry)] = true
			} else {
				report.Reattached--
				report.Missing = append(report.Missing, a.Entry.Conv)
				lost = append(lost, short(string(a.Entry.Conv)))
			}
		}
		if len(lost) > 0 {
			// The state machine reattached them, but this node could not rebuild them: the handover did not keep every
			// session, so the report must not say it did (Committed with Missing). Their conversations stay unadopted,
			// and node.update.confirm stays refused.
			report.Outcome = sessionhost.OutcomeRollbackFailed
			report.FailedStage = sessionhost.StageVerify
			if !pending.resume {
				report.FailedStage = sessionhost.StageRollback // where a take back fails (handover.Coordinator.TakeBack)
			}
			cause := fmt.Sprintf("restore failed for %s", strings.Join(lost, ", "))
			if report.Cause != "" {
				cause = report.Cause + "; " + cause
			}
			report.Cause = cause
		}
		for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
			if held[e.Conv] || slices.Contains(report.Missing, e.Conv) || isPTYEntry(e) {
				continue
			}
			accounted[runnerEntrySession(e)] = true // finished with evidence
			if s, err := host.Attach(ctx, e.Ref(), e.Cursor()); err == nil {
				n.restore(ctx, host, e, s)
				continue
			}
			retireRunnerRecord(n.dir, string(e.Conv))
			if err := host.Release(ctx, e.Ref(), "finished"); err != nil {
				n.logf("runner conv=%s: release a finished session: %v", short(string(e.Conv)), err)
			}
		}
	}
	runnerHandover.Lock()
	if tx := runnerHandover.tx; tx != nil {
		for conv := range accounted {
			tx.adopted[conv] = true
		}
		tx.done = true
	}
	runnerHandover.adopting = false
	runnerHandover.report = &report
	runnerHandover.Unlock()
}

// salvageRunnerHandover finishes a take back that failed: it is final, so the sessions it could not account for are
// released, the others are written as the same generation again and taken back once more. When it named none, or the
// second take back fails too, every session of the generation is released and the generation closed.
func (n runnerAdoption) salvageRunnerHandover(ctx context.Context, c *handover.Coordinator, store handover.Store, host runnerSessionHost, snap sessionhost.Snapshot, report sessionhost.Report, cause error) (sessionhost.Report, []sessionhost.Attached, sessionhost.Snapshot, error) {
	n.logf("runner handover: take back of generation %d failed: %v; keeping what can be kept", snap.Generation, cause)
	lost := map[sessionhost.ConvID]bool{}
	panes := map[sessionhost.ConvID]bool{} // herdr panes: herdr keeps them, so they are never released here
	for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
		if isPTYEntry(e) {
			panes[e.Conv] = true
		}
	}
	// With herdr panes in the take back an unexpected entry may be a pane herdr holds: only the runners the stdio host
	// lists are released.
	runners := map[sessionhost.ConvID]bool{}
	if len(panes) > 0 {
		if listed, lerr := host.List(ctx); lerr == nil {
			for _, h := range listed {
				runners[h.Conv] = true
			}
		}
	}
	for i, conv := range append(slices.Clone(report.Missing), report.Unexpected...) {
		lost[conv] = true
		if panes[conv] || (len(panes) > 0 && i >= len(report.Missing) && !runners[conv]) {
			continue
		}
		retireRunnerRecord(n.dir, string(conv))
		if err := host.Release(ctx, sessionhost.Ref{Conv: conv, Impl: sessionhost.ImplNodeRunner}, "not accounted for"); err != nil {
			n.logf("runner conv=%s: release: %v", short(string(conv)), err)
		}
	}
	// Only a take back that named what it could not account for is worth another try without those sessions; one that
	// failed otherwise (a digest or generation mismatch, a host that could not be listed) would fail the same way again.
	err := errors.New("nothing to leave out, so not tried again")
	if len(lost) > 0 {
		// The second try takes back the headless sessions alone: a herdr pane needs nothing taken back, and one the first
		// try could not account for may still be listed by herdr, which would fail the second try the same way.
		drop := func(e sessionhost.Hosted) bool { return lost[e.Conv] || panes[e.Conv] }
		again := snap
		again.Entries = slices.DeleteFunc(slices.Clone(snap.Entries), drop)
		again.Companions = slices.DeleteFunc(slices.Clone(snap.Companions), drop)
		retry := c
		err = nil
		if len(panes) > 0 {
			hooks := &runnerHooks{}
			retry, err = handover.New(store, []sessionhost.Host{host}, hooks, hooks, handover.WithInstance(n.version))
		}
		var written sessionhost.Snapshot
		if err == nil {
			written, err = store.Write(again)
		}
		if err == nil {
			var retried sessionhost.Report
			var attached []sessionhost.Attached
			retried, attached, err = retry.TakeBack(ctx, written.Generation)
			if err == nil {
				retried.Missing = append(retried.Missing, report.Missing...)
				retried.Unexpected = append(retried.Unexpected, report.Unexpected...)
				retried.Before = report.Before
				retried.Cause = cause.Error()
				return retried, attached, written, nil
			}
		}
	}
	for _, e := range append(slices.Clone(snap.Entries), snap.Companions...) {
		if panes[e.Conv] {
			continue
		}
		retireRunnerRecord(n.dir, string(e.Conv))
		if rerr := host.Release(ctx, e.Ref(), "take back failed"); rerr != nil {
			n.logf("runner conv=%s: release: %v", short(string(e.Conv)), rerr)
		}
	}
	if cerr := store.Commit(snap.Generation); cerr != nil {
		n.logf("runner handover: close generation %d: %v", snap.Generation, cerr)
	}
	return report, nil, snap, fmt.Errorf("%w; taking back the rest: %w", cause, err)
}

// counts: every runner the transaction counted, and the ones accounted for: taken over by this image (or finished
// with evidence after the exit), or finished before the exit.
func (tx *runnerTx) counts() (before, reattached int) {
	for _, conv := range tx.Runners {
		before++
		switch tx.Outcomes[conv] {
		case "finished":
			reattached++
		case "handed_over":
			if tx.adopted[conv] {
				reattached++
			}
		}
	}
	return before, reattached
}

// errRunnerHandoverIncomplete refuses node.update.confirm while the update's runners are not all accounted for: the
// hub must not confirm an image that cut a conversation, and the watchdog then restores the previous one.
var errRunnerHandoverIncomplete = errors.New("runner handover is not complete: confirmation refused")

// runnerHandoverConfirmable says whether node.update.confirm may go on for version.
func runnerHandoverConfirmable(version string) error {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	tx := runnerHandover.tx
	if tx == nil || tx.Target != version {
		return nil
	}
	if !tx.done || runnerHandover.adopting {
		return errRunnerHandoverIncomplete
	}
	if !tx.Exited && len(tx.Runners) > 0 {
		return errRunnerHandoverIncomplete // the old image never said what became of them
	}
	if before, reattached := tx.counts(); before != reattached {
		return errRunnerHandoverIncomplete
	}
	return nil
}

// runnerHandoverConfirmed drops the transaction once the update is confirmed: its counts are no longer needed.
func runnerHandoverConfirmed(version string) {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	if tx := runnerHandover.tx; tx != nil && tx.Target == version {
		runnerHandover.tx = nil
		if runnerHandover.dataDir != "" {
			_ = os.Remove(runnerTxPath(runnerHandover.dataDir))
		}
	}
}
