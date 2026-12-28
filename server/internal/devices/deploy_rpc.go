package devices

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// Adaptive chunk bounds for node.update.chunk over Persona Link / relayed RPC (#13761): each chunk is sent
// synchronously as JSON base64 (~4/3 raw size), so keeping each chunk well under the Link pong timeout avoids starving
// WebSocket pings on slow or high-RTT connections (both framed and unframed) while ramping quickly on fast links.
const (
	nodeUpdateMinChunk    = 16 << 10
	nodeUpdateInitChunk   = 64 << 10
	nodeUpdateMaxChunk    = proto.MachineFileUploadChunkBytes // 256 KiB raw (~341 KiB JSON base64)
	nodeUpdateChunkStep   = 4 << 10
	nodeUpdateTargetFloor = 250 * time.Millisecond
	nodeUpdateTargetCap   = 1500 * time.Millisecond
)

type nodeUpdateChunkSizer struct {
	min, max, cur int
	target        time.Duration
}

func newNodeUpdateChunkSizer(pingTimeout time.Duration) *nodeUpdateChunkSizer {
	if pingTimeout <= 0 {
		pingTimeout = link.PingTimeout
	}
	target := min(max(pingTimeout/4, nodeUpdateTargetFloor), nodeUpdateTargetCap)
	maxChunk := min(nodeUpdateMaxChunk, proto.UploadChunkBytes)
	init := nodeUpdateInitChunk
	if defaultTarget := link.PingTimeout / 4; target < defaultTarget {
		init = int(int64(nodeUpdateInitChunk) * int64(target) / int64(defaultTarget))
		maxChunk = int(int64(maxChunk) * int64(target) / int64(defaultTarget))
	}
	maxChunk = max((maxChunk/nodeUpdateChunkStep)*nodeUpdateChunkStep, nodeUpdateMinChunk)
	s := &nodeUpdateChunkSizer{
		min:    nodeUpdateMinChunk,
		max:    maxChunk,
		target: target,
	}
	s.cur = s.clamp(init)
	return s
}

func (s *nodeUpdateChunkSizer) next() int { return s.cur }

func (s *nodeUpdateChunkSizer) observe(sent int, elapsed time.Duration, stats rpc.LaneStats) {
	if sent <= 0 {
		return
	}
	var desired int
	if elapsed <= 0 {
		desired = s.cur * 2
	} else {
		desired = int(float64(sent) * s.target.Seconds() / elapsed.Seconds())
	}
	if desired > s.cur {
		// Grow at most 2x per chunk so a single highly-compressible section cannot jump straight to max.
		desired = min(desired, s.cur*2)
	}
	if stats.Framed && stats.RTT > 2*s.target {
		// Frames are already queueing toward the ping deadline: hold steady or shrink, never grow.
		desired = min(desired, s.cur)
		if stats.RTT > 3*s.target {
			desired = min(desired, s.cur/2)
		}
	}
	s.cur = s.clamp(desired)
}

func (s *nodeUpdateChunkSizer) clamp(n int) int {
	n = (n / nodeUpdateChunkStep) * nodeUpdateChunkStep
	return min(max(n, s.min), s.max)
}

// Package-level durations and queue bounds overridden by tests to exercise transfer,
// confirmation, and switching-window queueing deterministically.
var (
	nodeUpdateConfirmTimeout      = 2 * time.Minute
	nodeUpdateConfirmPoll         = time.Second
	nodeUpdateTransferStepTimeout = 2 * time.Minute
	switchingSendMaxWait          = 60 * time.Second
	switchingSendQueueMax         = 128
)

var errSwitchingQueueFull = errors.New("switching send queue is full")

func nodeUpdateTransferStep() time.Duration {
	if nodeUpdateTransferStepTimeout > 0 {
		return nodeUpdateTransferStepTimeout
	}
	return 2 * time.Minute
}

func switchingSendWaitLimit() time.Duration {
	if switchingSendMaxWait > 0 {
		return switchingSendMaxWait
	}
	return 60 * time.Second
}

func switchingSendQueueLimit() int {
	if switchingSendQueueMax > 0 {
		return switchingSendQueueMax
	}
	return 128
}

func isPostCommitPhase(phase string) bool {
	switch phase {
	case "draining", "restarting", "confirming", "switching":
		return true
	default:
		return false
	}
}

// switchingWaiter is one queued session.send or assistant.send waiting for a machine's
// switching handover window to finish.
type switchingWaiter struct {
	ready chan struct{}
	done  bool
}

// switchingQueue holds bounded per-machine session.send and assistant.send waiters during
// the switching window of a node handover. Guarded by Machine.mu.
type switchingQueue struct {
	active  bool
	waiters []*switchingWaiter
}

func isSwitchingQueuedMethod(method string) bool {
	return method == "session.send" || method == "assistant.send"
}

func (m *Machine) isSwitchingLocked() bool {
	return m.switching.active || m.deployPhase == "switching"
}

func (m *Machine) isSwitching() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isSwitchingLocked()
}

func (m *Machine) enterSwitching() {
	m.mu.Lock()
	m.switching.active = true
	m.mu.Unlock()
}

func (m *Machine) exitSwitching() {
	m.mu.Lock()
	m.releaseSwitchingLocked()
	m.mu.Unlock()
}

func (m *Machine) releaseSwitchingLocked() {
	m.switching.active = false
	if m.deployPhase == "switching" {
		m.deployPhase = ""
	}
	waiters := m.switching.waiters
	m.switching.waiters = nil
	for _, w := range waiters {
		if !w.done {
			w.done = true
			close(w.ready)
		}
	}
}

// cancelSwitchingWaiter removes w if switching has not already released it.
// It returns true when w was removed before release, false when switching already released it.
func (m *Machine) cancelSwitchingWaiter(w *switchingWaiter) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w.done {
		return false
	}
	w.done = true
	if i := slices.Index(m.switching.waiters, w); i >= 0 {
		m.switching.waiters = slices.Delete(m.switching.waiters, i, i+1)
	}
	return true
}

// waitSwitchingSend queues a session.send or assistant.send call while m is in its switching
// handover window, bounded by switchingSendMaxWait (60s) and switchingSendQueueMax. When
// switching finishes, queued callers wake immediately in FIFO order and resume sending to the node.
func (m *Machine) waitSwitchingSend(ctx context.Context, deadline *time.Time) error {
	m.mu.Lock()
	if !m.isSwitchingLocked() {
		m.mu.Unlock()
		return nil
	}
	if deadline.IsZero() {
		*deadline = time.Now().Add(switchingSendWaitLimit())
	}
	remaining := time.Until(*deadline)
	if remaining <= 0 {
		m.mu.Unlock()
		return reconnectingNotSent(context.DeadlineExceeded)
	}
	if len(m.switching.waiters) >= switchingSendQueueLimit() {
		m.mu.Unlock()
		return reconnectingNotSent(errSwitchingQueueFull)
	}
	w := &switchingWaiter{ready: make(chan struct{})}
	m.switching.waiters = append(m.switching.waiters, w)
	m.mu.Unlock()

	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-w.ready:
		return nil
	case <-timer.C:
		if m.cancelSwitchingWaiter(w) {
			return reconnectingNotSent(context.DeadlineExceeded)
		}
		return nil
	case <-ctx.Done():
		m.cancelSwitchingWaiter(w)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return reconnectingNotSent(ctx.Err())
		}
		return rpc.NotSent(ctx.Err())
	}
}

// The desired deployment survives a hub restart. Only the node's local recovery
// transaction lives beside its executable; hub state stays in Postgres settings.
type nodeDeployRecord struct {
	Development   *devicewire.DevelopmentTarget `json:"development,omitempty"`
	Source        string                        `json:"source,omitempty"`
	Target        string                        `json:"target"`
	TransactionID string                        `json:"transaction_id,omitempty"`
	State         string                        `json:"state"` // queued | succeeded | failed
	Phase         string                        `json:"phase,omitempty"`
	Error         string                        `json:"error,omitempty"`
	At            time.Time                     `json:"at"`
	// Fallback: the target is a fallback build (another version than the hub's), which only an explicit Redeploy
	// sends; a record queued for the hub's own version never resumes as one.
	Fallback bool `json:"fallback,omitempty"`
	// Resent: an automatic update sent once more because the machine answered on another build after this target had
	// succeeded (updateOnConnect); a machine back on another build after this one waits for Redeploy.
	Resent bool `json:"resent,omitempty"`
	// Auto: the manager made this attempt by itself (after the hub's update, on a reconnect, queued for an offline
	// machine), not a Redeploy; From: the build the machine ran when it started ("" when not known). A failed automatic
	// attempt is told to the owner once (deploy_notice.go). Records from before both read as a Redeploy's.
	Auto bool   `json:"auto,omitempty"`
	From string `json:"from,omitempty"`
	// Legacy Claude-only hot-update state (isolated in deploy_legacy.go, removed with that path).
	HotUpdate        bool                 `json:"hot_update,omitempty"`
	PreviousInstance proto.NodeInstanceID `json:"previous_instance,omitempty"`
	RunnersBefore    int                  `json:"runners_before,omitempty"`
	// SessionHost hot-handover tracking (session_host_v1): persisted across hub restarts so a replacement node
	// cannot silently drop session_host_v1 or skip generation verification.
	SessionHost        bool   `json:"session_host,omitempty"`
	PreviousGeneration uint64 `json:"previous_generation,omitempty"`
	ExpectedGeneration uint64 `json:"expected_generation,omitempty"`
	// BootstrapSizeCliff records that the running pre-#35419 node rejected an oversized (>256 MiB) RPC
	// package at node.update.begin so automatic updates do not loop until the node is upgraded once.
	// BootstrapSizeCliffNode records the stranded node's own version/instance separately from
	// From/PreviousInstance (legacy records without it fall back to From/PreviousInstance).
	BootstrapSizeCliff      bool                    `json:"bootstrap_size_cliff,omitempty"`
	BootstrapSizeCliffLimit int64                   `json:"bootstrap_size_cliff_limit,omitempty"`
	BootstrapSizeCliffNode  *bootstrapSizeCliffNode `json:"bootstrap_size_cliff_node,omitempty"`

	// Only the running attempt needs to know which RPCs preceded a save error.
	beginSent  bool
	commitSent bool
}

type nodeDeployWatch struct {
	id       string
	target   string
	draining chan struct{}
	handover chan struct{}
	failed   chan error
}

func newNodeDeployWatch(id, target string) *nodeDeployWatch {
	return &nodeDeployWatch{
		id:       id,
		target:   target,
		draining: make(chan struct{}, 1),
		handover: make(chan struct{}, 1),
		failed:   make(chan error, 1),
	}
}

func (m *Machine) setDeployWatch(w *nodeDeployWatch) func() {
	m.mu.Lock()
	m.deployWatch = w
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		if m.deployWatch == w {
			m.deployWatch = nil
		}
		m.mu.Unlock()
	}
}

// nodeUpdatePreflightFailed wakes only the deploy waiting on this upload's commit, draining, or confirmation.
func (m *Machine) nodeUpdatePreflightFailed(params json.RawMessage) {
	var failure proto.NodeUpdatePreflightFailure
	if json.Unmarshal(params, &failure) != nil || failure.Error == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.info.UpdateDraining != nil && (failure.ID == "" || string(m.info.UpdateDraining.ID) == failure.ID) {
		m.info.UpdateDraining = nil
	}
	if w := m.deployWatch; w != nil && w.id != "" && w.id == failure.ID {
		select {
		case w.failed <- errors.New(failure.Error):
		default:
		}
	}
}

func (m *Machine) clearDeployErr() {
	m.mu.Lock()
	changed := m.deployErr != "" || m.deployFailedInstance != ""
	m.deployErr = ""
	m.deployFailedInstance = ""
	m.clearBootstrapSizeCliffLocked()
	m.mu.Unlock()
	if changed {
		m.d.changed()
	}
}

func (d *Devices) deployContext() context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ctx != nil {
		return d.ctx
	}
	return context.Background()
}

// Called with m.mu held: residents that can update themselves use the same
// handover over stdio relays, SSH, tailcat, services and Persona Link.
func (m *Machine) rpcDeploymentLocked() bool {
	return m.residentUpdateLocked() || m.cfg.Kind == kindLink || m.cfg.Kind == kindService || m.derived || m.via == viaHub
}

func isMacBundleManaged(info proto.NodeInfo) bool {
	return info.UpdateManagedBy == proto.UpdateManagedByPersonaLinkApp || nodeHas(info, nodeproto.MacBundleUpdate)
}

func (m *Machine) residentUpdateLocked() bool {
	if isMacBundleManaged(m.info) {
		return false
	}
	return m.info.NodeUpdate && nodeHas(m.info, nodeproto.NodeUpdate)
}

// canDeployLocked: nil when the machine's node can be updated from here, else why not (an i18n.Message, but for
// the node's own reason, which comes in its words).
func (m *Machine) canDeployLocked() error {
	if isMacBundleManaged(m.info) {
		if m.info.NodeUpdateReason != "" {
			return errors.New(m.info.NodeUpdateReason)
		}
		return i18n.Err("devices-deploy.node_mac_app_bundle")
	}
	if m.cfg.Kind == "local" && !m.residentUpdateLocked() {
		return i18n.Err("hub-machine.deploy_local")
	}
	if m.rpcDeploymentLocked() && !m.residentUpdateLocked() {
		if m.info.NodeUpdateReason != "" {
			return errors.New(m.info.NodeUpdateReason)
		}
		return i18n.Err("hub-machine.deploy_upgrade_first")
	}
	if !m.online {
		return i18n.Err("hub-machine.deploy_offline")
	}
	return nil
}

func (m *Machine) deployRecordKey() string { return "node.deploy." + m.cfg.ID }

func (m *Machine) saveDeployRecord(ctx context.Context, record nodeDeployRecord) error {
	return m.saveDeployRecordWithContext(ctx, record, record.Phase, record.TransactionID, record.beginSent || record.TransactionID != "", record.commitSent)
}

func (m *Machine) saveDeployRecordWithContext(ctx context.Context, record nodeDeployRecord, phase, txID string, beginSent, commitSent bool) error {
	if m.d.opts.Store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(db.Background(ctx), 10*time.Second)
	defer cancel()
	if err := m.d.opts.Store.PutSetting(ctx, m.deployRecordKey(), record); err != nil {
		return formatDeploySaveError(m.cfg.ID, record.State, phase, txID, beginSent, commitSent, err)
	}
	return nil
}

func formatDeploySaveError(machineID, state, phase, txID string, beginSent, commitSent bool, err error) error {
	if phase == "" {
		phase = "none"
	}
	if txID != "" {
		return fmt.Errorf("machine=%s state=%s phase=%s begin_sent=%t commit_sent=%t tx_id=%s: %w",
			machineID, state, phase, beginSent, commitSent, txID, err)
	}
	return fmt.Errorf("machine=%s state=%s phase=%s begin_sent=%t commit_sent=%t: %w",
		machineID, state, phase, beginSent, commitSent, err)
}

func (m *Machine) deploymentPhase(ctx context.Context, record *nodeDeployRecord, phase string) error {
	record.Phase, record.At = phase, time.Now().UTC()
	if err := m.saveDeployRecord(ctx, *record); err != nil {
		return explain(i18n.Err("devices-deploy.save_progress_failed", i18n.Args{"err": err.Error()}), err)
	}
	m.mu.Lock()
	m.deployPhase = phase
	if phase == "switching" {
		m.switching.active = true
	} else {
		m.releaseSwitchingLocked()
	}
	m.mu.Unlock()
	m.d.changed()
	return nil
}

func (m *Machine) startRPCDeployment(pkg nodePackage, saved *nodeDeployRecord) error {
	_, err := m.startRPCDeploymentRun(pkg, saved)
	return err
}

func (m *Machine) startRPCDeploymentRun(pkg nodePackage, saved *nodeDeployRecord) (*deployRun, error) {
	return m.startRPCDeploymentRunOf(pkg, saved, false, false)
}

// startRPCDeploymentRunOf is startRPCDeploymentRun; auto marks a new record as an update the manager makes by itself,
// resent as updateOnConnect's second automatic attempt (nodeDeployRecord.Auto, Resent). A resumed record keeps its own.
func (m *Machine) startRPCDeploymentRunOf(pkg nodePackage, saved *nodeDeployRecord, auto, resent bool) (*deployRun, error) {
	m.deployRecordMu.Lock()
	m.mu.Lock()
	if m.deploying {
		run := m.deployRun
		m.mu.Unlock()
		m.deployRecordMu.Unlock()
		return run, nil
	}
	if err := m.canDeployLocked(); err != nil {
		m.mu.Unlock()
		m.deployRecordMu.Unlock()
		return nil, err
	}
	info := m.info
	sessionHost := nodeHas(m.info, nodeproto.SessionHost)
	initialPhase := legacyInitialDeployPhase(m.info)
	if sessionHost {
		initialPhase = "transferring"
	}
	if saved != nil && saved.Phase != "" {
		initialPhase = saved.Phase
	}
	var prevInstance proto.NodeInstanceID
	if m.info.Instance.Valid() {
		prevInstance = m.info.Instance.ID
	}
	var prevGen, expectedGen uint64
	if sessionHost {
		prevGen, expectedGen = observedHandoverGeneration(m.info)
	}
	from := m.info.Version
	run := m.beginDeployLocked(initialPhase)
	if initialPhase == "switching" {
		m.switching.active = true
	}
	m.mu.Unlock()
	ctx := m.d.deployContext()
	record := nodeDeployRecord{
		Development:        pkg.development,
		Target:             pkg.Version,
		State:              "queued",
		Phase:              initialPhase,
		At:                 time.Now().UTC(),
		Fallback:           pkg.Fallback,
		Resent:             resent,
		Auto:               auto,
		From:               from,
		PreviousInstance:   prevInstance,
		SessionHost:        sessionHost,
		PreviousGeneration: prevGen,
		ExpectedGeneration: expectedGen,
	}
	resuming := saved != nil
	if saved != nil {
		record = *saved
		if record.BootstrapSizeCliff && record.BootstrapSizeCliffNode == nil {
			record.setBootstrapSizeCliff(record.bootstrapSizeCliffIdentity(), record.BootstrapSizeCliffLimit)
		}
	} else if priorCliff := m.currentBootstrapSizeCliff(ctx, info); priorCliff.active {
		// Carry prior size-cliff knowledge across fresh attempts (such as manual Redeploy)
		// without mutating this attempt's From/PreviousInstance replacement-tracking fields;
		// it clears once the node proves it accepts >limit at node.update.begin or completes the upgrade.
		record.setBootstrapSizeCliff(priorCliff.node, priorCliff.limitBytes)
	}
	if err := m.saveDeployRecord(ctx, record); err != nil {
		err = explain(i18n.Err("devices-deploy.save_task_failed", i18n.Args{"err": err.Error()}), err)
		m.mu.Lock()
		m.endDeployLocked(err)
		m.releaseSwitchingLocked()
		m.mu.Unlock()
		m.deployRecordMu.Unlock()
		return nil, err
	}
	m.deployRecordMu.Unlock()
	m.d.changed()
	go m.runRPCDeploymentWith(ctx, pkg, record, resuming)
	return run, nil
}

func (m *Machine) runRPCDeployment(ctx context.Context, pkg nodePackage, record nodeDeployRecord) {
	m.runRPCDeploymentWith(ctx, pkg, record, isPostCommitPhase(record.Phase))
}

func (m *Machine) runRPCDeploymentWith(ctx context.Context, pkg nodePackage, record nodeDeployRecord, resuming bool) {
	m.mu.Lock()
	already := resuming && m.online && replacementProcessReady(m.info, &record, nil, m.peer, "")
	resumingDrain := !already && !record.SessionHost && record.Phase == "draining" && matchesDrainingInfo(record, m.info)
	resumingSessionHost := !already && resuming && record.SessionHost && record.Phase == "switching" &&
		m.online && m.info.Version == record.Target && !samePreviousInstance(m.info, record)
	m.mu.Unlock()
	var bin string
	var err error
	if !already && !resumingDrain && !resumingSessionHost { // a release's build is downloaded and checked first (phase transferring)
		if pkg.path == "" {
			err = m.deploymentPhase(ctx, &record, "transferring")
		}
		if err == nil {
			bin, err = m.fetchDeployment(ctx, pkg)
			m.mu.Lock()
			record.Source = m.deploySource
			curInfo := m.info
			m.mu.Unlock()
			if err == nil && bin != "" && record.Auto {
				if realSize := fileSize(bin); realSize > 0 {
					if cliff, blocked := m.queuedRecordBlockedBySizeCliffState(curInfo, record, realSize); blocked {
						err = m.failAutoBootstrapSizeCliff(&record, cliff, realSize)
					} else if record.BootstrapSizeCliff {
						record.clearBootstrapSizeCliff()
					}
				}
			}
		}
	}
	if err == nil {
		err = m.performRPCDeploymentWith(ctx, bin, &record, resuming)
	}
	if ctx.Err() == nil {
		lastPhase, lastTxID := record.Phase, record.TransactionID
		beginSent := record.beginSent || lastTxID != ""
		record.State, record.Phase, record.TransactionID, record.Error, record.At = "succeeded", "", "", "", time.Now().UTC()
		if err != nil {
			record.State, record.Error = "failed", err.Error()
		} else {
			record.clearBootstrapSizeCliff()
		}
		if saveErr := m.saveDeployRecordWithContext(ctx, record, lastPhase, lastTxID, beginSent, record.commitSent); saveErr != nil {
			m.d.logf("[%s] save node deployment: %v", m.cfg.ID, saveErr)
			if err == nil {
				err = explain(i18n.Err("devices-deploy.save_result_failed", i18n.Args{"err": saveErr.Error()}), saveErr)
			}
		}
	}
	if err == nil && ctx.Err() == nil {
		m.refreshRelay(ctx) // the ssh relay of a resident persona-node (deploy_relay.go): after the record is kept
	}
	m.mu.Lock()
	m.endDeployLocked(err)
	m.releaseSwitchingLocked()
	if err != nil && ctx.Err() == nil {
		m.deployErr = err.Error()
		failedInstance := record.PreviousInstance
		if m.info.Instance.Valid() {
			failedInstance = m.info.Instance.ID
		}
		m.deployFailedInstance = failedInstance
		if record.BootstrapSizeCliff {
			m.recordBootstrapSizeCliffLocked(record.bootstrapSizeCliffIdentity(), record.BootstrapSizeCliffLimit)
		} else {
			m.clearBootstrapSizeCliffLocked()
		}
	} else if err == nil && ctx.Err() == nil {
		m.clearBootstrapSizeCliffLocked()
	}
	m.mu.Unlock()
	if err != nil {
		m.d.logf("[%s] node update: %v", m.cfg.ID, err)
	} else {
		m.d.logf("[%s] node update confirmed: %s", m.cfg.ID, record.Target)
	}
	m.d.changed()
	m.tellAutoUpdateFailed(ctx, record)
}

func (m *Machine) performRPCDeployment(ctx context.Context, bin string, record *nodeDeployRecord) error {
	return m.performRPCDeploymentWith(ctx, bin, record, isPostCommitPhase(record.Phase))
}

func (m *Machine) performRPCDeploymentWith(ctx context.Context, bin string, record *nodeDeployRecord, resuming bool) error {
	if record.Target == "" {
		return i18n.Err("devices-deploy.not_confirmed")
	}
	m.mu.Lock()
	sessionHost := record.SessionHost || (!isPostCommitPhase(record.Phase) && nodeHas(m.info, nodeproto.SessionHost))
	m.mu.Unlock()
	var err error
	if !sessionHost {
		err = m.legacyNodeUpdate(ctx, bin, record, resuming)
	} else {
		err = m.performSessionHostDeployment(ctx, bin, record, resuming)
	}
	var cliff *bootstrapSizeCliffError
	if errors.As(err, &cliff) {
		return m.handleBootstrapSizeCliff(ctx, bin, record, cliff)
	}
	return err
}

func (m *Machine) performSessionHostDeployment(ctx context.Context, bin string, record *nodeDeployRecord, resuming bool) error {
	m.mu.Lock()
	already := resuming && m.online && replacementProcessReady(m.info, record, nil, m.peer, "")
	resumingSwitching := !already && resuming && record.SessionHost && record.Phase == "switching" &&
		m.online && m.info.Version == record.Target && !samePreviousInstance(m.info, *record)
	m.mu.Unlock()
	if already || resumingSwitching {
		record.beginSent = record.TransactionID != ""
		record.commitSent = true
		return m.confirmSessionHostDeployment(ctx, record, nil, nil, "")
	}
	record.TransactionID = ""
	record.beginSent = false
	record.commitSent = false
	record.SessionHost = true
	outcome, err := m.transferAndCommitSessionHostUpdate(ctx, bin, record)
	if err != nil {
		return err
	}
	defer outcome.clearWatch()
	return m.confirmSessionHostDeployment(ctx, record, outcome.watch, outcome.commitPeer, outcome.preVersion)
}

type sessionHostCommitOutcome struct {
	watch      *nodeDeployWatch
	clearWatch func()
	commitPeer *rpc.Peer
	preVersion string
}

type nodeUpdatePayload struct {
	params       proto.NodeUpdateBeginParams
	transferSize int64
	file         *os.File
	cleanup      func()
}

type countWriter struct {
	n int64
}

func (w *countWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

// prepareNodeUpdatePayload hashes bin and, when useGzip is true, streams it into a
// temporary gzip file (level 6) in one pass so large binaries are never buffered in RAM.
func prepareNodeUpdatePayload(bin, version string, useGzip bool) (*nodeUpdatePayload, error) {
	f, err := os.Open(bin)
	if err != nil {
		return nil, explain(i18n.Err("devices-deploy.open_package_failed", i18n.Args{"err": err.Error()}), err)
	}
	stat, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	rawSize := stat.Size()
	rawHash := sha256.New()
	if !useGzip {
		if _, err := io.Copy(rawHash, f); err != nil {
			_ = f.Close()
			return nil, err
		}
		return &nodeUpdatePayload{
			params: proto.NodeUpdateBeginParams{
				Size:    rawSize,
				SHA256:  hex.EncodeToString(rawHash.Sum(nil)),
				Version: version,
			},
			transferSize: rawSize,
			file:         f,
			cleanup:      func() { _ = f.Close() },
		}, nil
	}
	tmp, err := os.CreateTemp("", "persona-node-update-*.gz")
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	gzHash := sha256.New()
	var gzCount countWriter
	zw, err := gzip.NewWriterLevel(io.MultiWriter(tmp, gzHash, &gzCount), 6)
	if err != nil {
		_ = f.Close()
		cleanupTmp()
		return nil, err
	}
	_, copyErr := io.Copy(zw, io.TeeReader(f, rawHash))
	closeErr := zw.Close()
	_ = f.Close()
	if copyErr != nil {
		cleanupTmp()
		return nil, copyErr
	}
	if closeErr != nil {
		cleanupTmp()
		return nil, closeErr
	}
	return &nodeUpdatePayload{
		params: proto.NodeUpdateBeginParams{
			Size:             rawSize,
			SHA256:           hex.EncodeToString(rawHash.Sum(nil)),
			Version:          version,
			Encoding:         proto.NodeUpdateEncodingGzip,
			CompressedSize:   gzCount.n,
			CompressedSHA256: hex.EncodeToString(gzHash.Sum(nil)),
		},
		transferSize: gzCount.n,
		file:         tmp,
		cleanup:      cleanupTmp,
	}, nil
}

// uploadNodeUpdateBinary hashes bin (and gzip-compresses it when the target node
// advertises node_update_gzip_v1) and transfers it over node.update.begin/chunk.
// On success the returned abort function cancels the transaction unless the caller commits it.
func (m *Machine) uploadNodeUpdateBinary(
	ctx context.Context,
	bin string,
	record *nodeDeployRecord,
	prepareLocked func(),
) (*rpc.Peer, string, string, func(), error) {
	m.mu.Lock()
	useGzip := nodeHas(m.info, nodeproto.NodeUpdateGzip)
	m.mu.Unlock()
	payload, err := prepareNodeUpdatePayload(bin, record.Target, useGzip)
	if err != nil {
		return nil, "", "", nil, err
	}
	defer payload.cleanup()
	m.mu.Lock()
	peer := m.peer
	preVersion := m.info.Version
	var preInstance proto.NodeInstanceID
	if m.info.Instance.Valid() {
		preInstance = m.info.Instance.ID
	}
	if record.BootstrapSizeCliff && record.BootstrapSizeCliffNode == nil {
		record.setBootstrapSizeCliff(record.bootstrapSizeCliffIdentity(), record.BootstrapSizeCliffLimit)
	}
	record.PreviousInstance = preInstance
	if prepareLocked != nil {
		prepareLocked()
	}
	m.mu.Unlock()
	if err := m.deploymentPhase(ctx, record, "transferring"); err != nil {
		return nil, "", "", nil, err
	}
	if peer == nil {
		return nil, "", "", nil, errOffline
	}
	if useGzip {
		pct := float64(payload.transferSize) * 100 / float64(max(payload.params.Size, 1))
		m.d.logf("[%s] node update transfer %s: encoding=gzip compressed=%d uncompressed=%d (%.1f%%)",
			m.cfg.ID, record.Target, payload.transferSize, payload.params.Size, pct)
	} else {
		m.d.logf("[%s] node update transfer %s: encoding=raw size=%d",
			m.cfg.ID, record.Target, payload.transferSize)
	}
	stepTimeout := nodeUpdateTransferStep()
	beginCtx, cancelBegin := context.WithTimeout(ctx, stepTimeout)
	begin, err := buswire.Call(beginCtx, peer, devicewire.NodeUpdateBeginMethod, payload.params)
	cancelBegin()
	if err != nil {
		if limit, cliff := nodeupdate.IsBootstrapSizeCliff(payload.params, err); cliff {
			return nil, "", "", nil, &bootstrapSizeCliffError{
				sizeBytes:  payload.params.Size,
				limitBytes: limit,
				target:     record.Target,
				from:       preVersion,
				instance:   preInstance,
				cause:      err,
			}
		}
		return nil, "", "", nil, explain(i18n.Err("devices-deploy.prepare_failed", i18n.Args{"err": err.Error()}), err)
	}
	if begin.ID == "" {
		return nil, "", "", nil, i18n.Err("devices-deploy.bad_transaction")
	}
	if record.BootstrapSizeCliff && payload.params.Size > effectiveSizeCliffLimit(record.BootstrapSizeCliffLimit) {
		record.clearBootstrapSizeCliff()
	}
	record.beginSent = true
	record.TransactionID = begin.ID
	abort := func() {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = buswire.Call(actx, peer, devicewire.NodeUpdateAbortMethod, proto.NodeUpdateAbortParams{ID: begin.ID})
	}
	ok := false
	defer func() {
		if !ok {
			abort()
		}
	}()
	if begin.Offset < 0 || begin.Offset > payload.transferSize {
		return nil, "", "", nil, i18n.Err("devices-deploy.bad_offset")
	}
	if _, err := payload.file.Seek(begin.Offset, io.SeekStart); err != nil {
		return nil, "", "", nil, err
	}
	pingTimeout := link.PingTimeout
	if m.d != nil {
		_, pingTimeout, _ = m.d.linkPingTimes()
	}
	sizer := newNodeUpdateChunkSizer(pingTimeout)
	buf := make([]byte, sizer.max)
	for offset := begin.Offset; offset < payload.transferSize; {
		want := min(int64(sizer.next()), payload.transferSize-offset)
		n, err := io.ReadFull(payload.file, buf[:want])
		if err != nil {
			return nil, "", "", nil, explain(i18n.Err("devices-deploy.read_package_failed", i18n.Args{"err": err.Error()}), err)
		}
		began := time.Now()
		chunkCtx, cancelChunk := context.WithTimeout(ctx, stepTimeout)
		chunk, err := buswire.Call(chunkCtx, peer, devicewire.NodeUpdateChunkMethod, proto.NodeUpdateChunkParams{
			ID: begin.ID, Offset: offset, Data: buf[:n],
		})
		cancelChunk()
		if err != nil {
			return nil, "", "", nil, explain(i18n.Err("devices-deploy.transfer_failed", i18n.Args{"err": err.Error()}), err)
		}
		offset += int64(n)
		if chunk.Offset != offset {
			return nil, "", "", nil, i18n.Err("devices-deploy.wrong_offset")
		}
		if offset < payload.transferSize {
			sizer.observe(n, time.Since(began), peer.LaneStats())
		}
	}
	if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
		return nil, "", "", nil, err
	}
	ok = true
	return peer, preVersion, begin.ID, abort, nil
}

func (m *Machine) transferAndCommitSessionHostUpdate(ctx context.Context, bin string, record *nodeDeployRecord) (sessionHostCommitOutcome, error) {
	peer, preVersion, txID, abort, err := m.uploadNodeUpdateBinary(ctx, bin, record, func() {
		record.SessionHost = true
		record.HotUpdate = false
		record.RunnersBefore = 0
		record.PreviousGeneration, record.ExpectedGeneration = observedHandoverGeneration(m.info)
	})
	if err != nil {
		return sessionHostCommitOutcome{}, err
	}
	committed := false
	defer func() {
		if !committed {
			abort()
			m.exitSwitching()
		}
	}()
	if err := m.deploymentPhase(ctx, record, "switching"); err != nil {
		return sessionHostCommitOutcome{}, err
	}
	watch := newNodeDeployWatch(txID, record.Target)
	clearWatch := m.setDeployWatch(watch)
	record.commitSent = true
	commit, cancelCommit := context.WithTimeout(ctx, deployCommitWait())
	_, err = buswire.Call(commit, peer, devicewire.NodeUpdateCommitMethod, proto.NodeUpdateCommitParams{ID: txID})
	cancelCommit()
	if err != nil {
		if ctx.Err() != nil {
			clearWatch()
			return sessionHostCommitOutcome{}, ctx.Err()
		}
		var remote *rpc.Error
		if errors.As(err, &remote) {
			record.commitSent = false
			clearWatch()
			return sessionHostCommitOutcome{}, explain(i18n.Err("devices-deploy.install_update_failed", i18n.Args{"err": err.Error()}), err)
		}
		// A lost commit response is ambiguous: the node may already have handed over.
		// Never confirm until the replacement reports a passing node.info.handover.
		m.d.logf("[%s] node update commit response lost, checking handover reconnect: %v", m.cfg.ID, err)
	}
	committed = true
	return sessionHostCommitOutcome{
		watch:      watch,
		clearWatch: clearWatch,
		commitPeer: peer,
		preVersion: preVersion,
	}, nil
}

// deployCommitWait is how long a deploy waits for node.update.commit's answer. The node answers only after the
// upload's self-checks, which endpoint protection scanning a new file can hold for up to a minute each
// (nodeupdate.CommitWait). Waiting less takes a slow answer for a lost one: the deploy then waits for a reconnect, and a
// check that failed shows as not_confirmed two minutes later instead of as itself.
func deployCommitWait() time.Duration { return nodeupdate.CommitWait() + 10*time.Second }

func confirmNodeUpdate(ctx context.Context, peer *rpc.Peer, version string) error {
	confirm, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := buswire.Call(confirm, peer, devicewire.NodeUpdateConfirmMethod, proto.NodeUpdateConfirmParams{Version: version})
	return err
}

// nextConfirmError keeps the node's own refusal when the last confirm call was cut off by the deadline. The refusal
// explains why the replacement was not confirmed; a final context deadline exceeded only says that the wait ended.
func nextConfirmError(previous, current error) error {
	if previous != nil && current != nil &&
		(errors.Is(current, context.DeadlineExceeded) || errors.Is(current, context.Canceled)) &&
		!errors.Is(previous, context.DeadlineExceeded) && !errors.Is(previous, context.Canceled) {
		return previous
	}
	return current
}

// confirmSessionHostDeployment polls node.info on a session_host_v1 node until its handover
// report passes strict manifest, digest and generation verification, then sends node.update.confirm.
// On any terminal mismatch or timeout, confirmation is withheld so the node watchdog rolls back,
// and a deterministic structured deploy_error is returned.
func (m *Machine) confirmSessionHostDeployment(
	ctx context.Context,
	record *nodeDeployRecord,
	watch *nodeDeployWatch,
	commitPeer *rpc.Peer,
	preVersion string,
) error {
	defer m.exitSwitching()
	var preflightFailed <-chan error
	if watch != nil {
		preflightFailed = watch.failed
	}
	select {
	case err := <-preflightFailed:
		return err
	default:
	}
	if err := m.deploymentPhase(ctx, record, "switching"); err != nil {
		return err
	}
	timeout := nodeUpdateConfirmTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	poll := nodeUpdateConfirmPoll
	if poll <= 0 {
		poll = time.Second
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastConfirmErr error
	for {
		m.mu.Lock()
		peer, online, info := m.peer, m.online, m.info
		m.mu.Unlock()
		// Reattachment, verification, or an in-place failure/rollback (before process replacement)
		// may update node.info after commit. Refresh node.info on every poll while handover is not
		// yet verified so both completion and same-peer failures surface immediately.
		if online && peer != nil && verifySessionHostHandover(info, record) != nil {
			query, qcancel := context.WithTimeout(deadline, 10*time.Second)
			refreshed, err := buswire.Call(query, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{})
			qcancel()
			if err == nil && refreshed.Version != "" {
				m.mu.Lock()
				if m.peer == peer && m.online {
					m.info, info = refreshed, refreshed
				} else {
					online = false
				}
				m.mu.Unlock()
				m.d.changed()
			}
		}
		if online && peer != nil {
			if verr := verifySessionHostHandover(info, record); verr != nil && verr.terminal {
				txMatches := info.Handover != nil && record.TransactionID != "" && string(info.Handover.Update) == record.TransactionID
				if txMatches || info.Version == record.Target {
					return verr
				}
			}
		}
		if online && peer != nil && replacementProcessReady(info, record, commitPeer, peer, preVersion) {
			if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
				return err
			}
			if err := confirmNodeUpdate(deadline, peer, record.Target); err == nil {
				return nil
			} else {
				lastConfirmErr = nextConfirmError(lastConfirmErr, err)
			}
		} else {
			lastConfirmErr = nil
		}
		timer := time.NewTimer(poll)
		select {
		case err := <-preflightFailed:
			timer.Stop()
			return err
		case <-deadline.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m.mu.Lock()
			finalInfo, finalOnline := m.info, m.online
			m.mu.Unlock()
			return sessionHostTimeoutError(finalInfo, finalOnline, record, lastConfirmErr)
		case <-timer.C:
		}
	}
}

// Confirm a healthy replacement even if the hub restarted during transfer. An
// unconfirmed target must never remain installed just because a worker vanished.
//
// A queued update that has not been sent yet goes in its turn in the fleet's queue (fleet_updates.go, #28256), as
// updateOnConnect's does; confirming or resuming one already installed does not wait.
func (m *Machine) nodeUpdateConnected(ctx context.Context, peer *rpc.Peer, info proto.NodeInfo) {
	m.nodeUpdateConnectedAt(ctx, peer, info, false)
}

// nodeUpdateConnectedAt is nodeUpdateConnected; turn: the fleet's queue has given this machine its turn, so a queued
// update that has not been sent yet starts now instead of being queued. At its turn, the connection it was queued on
// is looked at only while it is still the machine's: a newer one looked again itself.
func (m *Machine) nodeUpdateConnectedAt(ctx context.Context, peer *rpc.Peer, info proto.NodeInfo, turn bool) {
	if turn {
		m.mu.Lock()
		gone := !m.online || peer != nil && m.peer != peer
		m.mu.Unlock()
		if gone {
			return
		}
	}
	cfg := m.d.config()
	m.mu.Lock()
	active, linked := m.deploying, m.rpcDeploymentLocked()
	m.mu.Unlock()
	// The active worker owns confirmation, including its handover evidence.
	if active {
		return
	}
	// Read persisted handover intent before any eager confirmation. A replacement
	// that drops session_host_v1 or hot-update capability must not accidentally disarm its rollback watchdog.
	var record nodeDeployRecord
	found := false
	var err error
	if m.d.opts.Store != nil {
		load, cancel := context.WithTimeout(ctx, 10*time.Second)
		found, err = m.d.opts.Store.Setting(load, m.deployRecordKey(), &record)
		cancel()
		if err != nil {
			m.d.logf("[%s] read confirmation guard: %v", m.cfg.ID, err)
			return
		}
	}
	confirmedVersion := ""
	currentTarget := m.d.nodeTarget(info)
	matchesCurrent := info.Version != "" && (info.Version == cfg.HubVersion || (currentTarget != "" && info.Version == currentTarget))
	unreplacedInstance := found && record.PreviousInstance != "" && ((info.Instance.Valid() && info.Instance.ID == record.PreviousInstance) ||
		(!info.Instance.Valid() && nodeHas(info, nodeproto.NodeInstance)))
	if info.NodeUpdate && peer != nil && !cfg.DevelopmentHold && matchesCurrent && !unreplacedInstance &&
		!record.HotUpdate && !record.SessionHost &&
		!nodeHas(info, nodeproto.NodeHotUpdate) && !nodeHas(info, nodeproto.SessionHost) &&
		hotUpdateReady(info, nil) && m.d.CheckDevelopmentTarget(ctx, cfg.DevelopmentTarget) == nil {
		if err := confirmNodeUpdate(ctx, peer, info.Version); err != nil {
			m.d.logf("[%s] confirm connected node update: %v", m.cfg.ID, err)
		} else {
			confirmedVersion = info.Version
		}
	}
	if m.d.opts.Store == nil {
		if matchesCurrent && (!info.NodeUpdate || confirmedVersion == info.Version) {
			m.clearDeployErr()
		}
		return
	}
	if err != nil || !found {
		if err != nil {
			m.d.logf("[%s] load pending node update: %v", m.cfg.ID, err)
		} else if matchesCurrent && (!info.NodeUpdate || confirmedVersion == info.Version) {
			m.clearDeployErr()
		}
		return
	}
	if record.Source != "" {
		m.mu.Lock()
		m.deploySource, m.deployVersion = record.Source, record.Target
		m.mu.Unlock()
	}
	if record.Development != nil && m.d.CheckDevelopmentTarget(ctx, record.Development) != nil {
		return
	}
	if record.State != "queued" {
		if record.State == "failed" {
			matchesRecord := info.Version != "" && info.Version == record.Target
			if !unreplacedInstance && (matchesRecord || matchesCurrent) && !(record.Development != nil && cfg.DevelopmentHold) {
				allowLateConfirm := false
				if record.SessionHost {
					allowLateConfirm = matchesRecord && verifySessionHostHandover(info, &record) == nil
				} else if !record.HotUpdate {
					allowLateConfirm = hotUpdateReady(info, &record)
				}
				if info.NodeUpdate && peer != nil && confirmedVersion != info.Version && allowLateConfirm {
					if cerr := confirmNodeUpdate(ctx, peer, info.Version); cerr != nil {
						m.d.logf("[%s] confirm late node update: %v", m.cfg.ID, cerr)
					} else {
						confirmedVersion = info.Version
					}
				}
				if !info.NodeUpdate || confirmedVersion == info.Version {
					if matchesRecord {
						record.State, record.Phase, record.TransactionID, record.Error, record.At = "succeeded", "", "", "", time.Now().UTC()
						record.clearBootstrapSizeCliff()
					} else {
						record = nodeDeployRecord{Target: info.Version, State: "succeeded", At: time.Now().UTC()}
					}
					if saveErr := m.saveDeployRecord(ctx, record); saveErr != nil {
						m.d.logf("[%s] clear stale failed node deployment: %v", m.cfg.ID, saveErr)
					}
					m.clearDeployErr()
					return
				}
			}
			if linked {
				m.mu.Lock()
				m.deployErr = record.Error
				failedInstance := record.PreviousInstance
				if info.Instance.Valid() {
					failedInstance = info.Instance.ID
				}
				m.deployFailedInstance = failedInstance
				if record.BootstrapSizeCliff {
					m.recordBootstrapSizeCliffLocked(record.bootstrapSizeCliffIdentity(), record.BootstrapSizeCliffLimit)
				}
				m.mu.Unlock()
				m.d.changed()
			}
		} else if record.State == "succeeded" && info.Version != "" && info.Version == record.Target {
			m.clearDeployErr()
		}
		return
	}
	if !linked || isMacBundleManaged(info) {
		return
	}
	drainingNow := !record.SessionHost && record.Phase == "draining" && matchesDrainingInfo(record, info)
	var sessionHostErr *handoverDeployError
	sessionHostPending := false
	sessionHostTerminal := false
	if record.SessionHost && record.Phase == "switching" {
		sessionHostErr = verifySessionHostHandover(info, &record)
		txMatches := info.Handover != nil && record.TransactionID != "" && string(info.Handover.Update) == record.TransactionID
		if sessionHostErr != nil && sessionHostErr.terminal && (txMatches || info.Version == record.Target) {
			sessionHostTerminal = true
		} else if info.Version == record.Target && !unreplacedInstance {
			sessionHostPending = true
		}
	}
	// A Hub-only update must not resume an old queued transfer. Confirmation of
	// already installed candidates (including an in-progress drain or pending session_host_v1 report) remains allowed.
	if !m.d.config().AutoUpdateNodes && !replacementProcessReady(info, &record, nil, peer, "") && !drainingNow && !sessionHostPending && !sessionHostTerminal {
		return
	}
	installed := record.Phase == "restarting" || record.Phase == "confirming" || record.Phase == "switching"
	if (installed || record.Phase == "draining") && replacementProcessReady(info, &record, nil, peer, "") {
		// Running what it was sent: confirmed, whatever the target is now (a newer one, or one not known while the
		// release site is away, is no reason to let the node roll a working update back; updateOnConnect moves it on).
		err = m.startRPCDeployment(nodePackage{Version: record.Target}, &record)
	} else if sessionHostTerminal {
		err = sessionHostErr
	} else if sessionHostPending {
		// Replacement is up on the target build after a hub restart, still finalizing node.info.handover.
		err = m.startRPCDeployment(nodePackage{Version: record.Target}, &record)
	} else if drainingNow {
		// Still draining the committed update on the old version after a hub restart:
		// resume waiting for handover and confirmation without misclassifying as rolled_back.
		err = m.startRPCDeployment(nodePackage{Version: record.Target}, &record)
	} else {
		target, known := m.d.resolvedTargetKnown(ctx, info)
		switch {
		case !known:
			// The release site does not answer, so what the node should run is not known: the record waits for the
			// next connection rather than fail because of the site.
			m.d.logf("[%s] queued node update to %s: which build it should run is not known now; it waits", m.cfg.ID, record.Target)
			return
		case record.Target != target:
			err = i18n.Err("devices-deploy.hub_changed")
		case installed || record.Phase == "draining":
			// An accepted install (or a drain that is no longer active on the node) may have rolled back while the
			// hub was down. Do not automatically reinstall a build that just failed to start.
			err = i18n.Err("devices-deploy.rolled_back")
		default:
			pkg := nodePackage{Version: record.Target} // running it already: only confirmed
			if !replacementProcessReady(info, &record, nil, peer, "") {
				if !turn {
					m.d.queueFleetUpdate(m, func(ctx context.Context) { m.nodeUpdateConnectedAt(ctx, peer, info, true) })
					return
				}
				pkg, err = m.d.nodePackageForInfo(ctx, info)
				if err == nil && (pkg.Version != record.Target || pkg.Fallback && !record.Fallback) {
					// The build found now is another one than the record's, or the same version now as a fallback (the
					// hub moved to a version without a release of its own): what was queued for the hub's version
					// does not go out as a fallback by itself.
					err = i18n.Err("devices-deploy.hub_changed")
				}
				if err == nil {
					if pkgSize := packageKnownSize(pkg); pkgSize > 0 {
						if limit, blocked := m.queuedRecordBlockedBySizeCliff(info, record, pkgSize); blocked {
							m.pauseQueuedSizeCliffRecord(ctx, peer, info, record, limit, pkgSize)
							return
						}
						if record.BootstrapSizeCliff {
							record.clearBootstrapSizeCliff()
						}
					}
				}
			}
			if err == nil {
				err = m.startRPCDeployment(pkg, &record)
			}
		}
	}
	if err != nil {
		record.State, record.Phase, record.TransactionID, record.Error = "failed", "", "", err.Error()
		_ = m.saveDeployRecord(ctx, record)
		m.mu.Lock()
		m.deployErr = err.Error()
		failedInstance := record.PreviousInstance
		if info.Instance.Valid() {
			failedInstance = info.Instance.ID
		}
		m.deployFailedInstance = failedInstance
		if record.BootstrapSizeCliff {
			m.recordBootstrapSizeCliffLocked(record.bootstrapSizeCliffIdentity(), record.BootstrapSizeCliffLimit)
		}
		m.mu.Unlock()
		m.d.changed()
		if !hubMovedOn(err) { // a newer build replaces it: updateOnConnect sends that one, nothing to tell
			m.tellAutoUpdateFailed(ctx, record) // a queued automatic update that cannot go on
		}
	}
}

// hubMovedOn: err is a queued update's target left behind by the hub's version (devices-deploy.hub_changed).
func hubMovedOn(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "devices-deploy.hub_changed"
}

func (m *Machine) queueOfflineNodeUpdate(ctx context.Context) error {
	m.mu.Lock()
	info := m.info // as it was last connected
	m.mu.Unlock()
	if isMacBundleManaged(info) {
		return nil
	}
	pkg, known := m.d.resolvedPackageKnown(ctx, info)
	if !known {
		return errors.New("which build it should run is not known now (the release site does not answer): queued on its next connection instead")
	}
	if pkg.Fallback {
		m.d.logf("update: [%s] build %s is a fallback (not the hub's version): not queued, sent only on Redeploy", m.cfg.ID, pkg.Version)
		return nil
	}
	if limit, blocked := m.autoUpdateBlockedBySizeCliff(ctx, info, packageKnownSize(pkg)); blocked {
		m.d.logf("update: [%s] node %s stays blocked by the %s MiB RPC bootstrap size cliff; skipping queued update to %s",
			m.cfg.ID, info.Version, formatLimitMiB(limit), pkg.Version)
		return nil
	}
	var prevInstance proto.NodeInstanceID
	if info.Instance.Valid() {
		prevInstance = info.Instance.ID
	}
	sessionHost := nodeHas(info, nodeproto.SessionHost)
	phase := "waiting_idle"
	var prevGen, expectedGen uint64
	if sessionHost {
		phase = "transferring"
		prevGen, expectedGen = observedHandoverGeneration(info)
	}
	record := nodeDeployRecord{
		Development:        pkg.development,
		Target:             pkg.Version,
		State:              "queued",
		Phase:              phase,
		At:                 time.Now().UTC(),
		Auto:               true, // only the fleet update after the hub's queues one (updateNodes)
		From:               info.Version,
		PreviousInstance:   prevInstance,
		SessionHost:        sessionHost,
		PreviousGeneration: prevGen,
		ExpectedGeneration: expectedGen,
	}
	return m.saveDeployRecord(ctx, record)
}

// TriggerBundleUpdate asks a bundle-managed macOS node (mac_bundle_update_v1) to check for a Persona Link.app update.
func (d *Devices) TriggerBundleUpdate(ctx context.Context, id, channel string) (proto.NodeUpdateTriggerBundleResult, error) {
	if err := ctx.Err(); err != nil {
		return proto.NodeUpdateTriggerBundleResult{}, err
	}
	m := d.machineByID(id)
	if m == nil {
		return proto.NodeUpdateTriggerBundleResult{}, errUnknownMachine
	}
	m.mu.Lock()
	online, info := m.online, m.info
	m.mu.Unlock()
	if !online {
		return proto.NodeUpdateTriggerBundleResult{}, i18n.Err("hub-machine.deploy_offline")
	}
	if !isMacBundleManaged(info) {
		return proto.NodeUpdateTriggerBundleResult{}, errors.New("machine updates are not bundle-managed")
	}
	var res proto.NodeUpdateTriggerBundleResult
	if err := m.call(ctx, nodeproto.MethodUpdateTriggerBundle, proto.NodeUpdateTriggerBundleParams{Channel: channel}, &res); err != nil {
		return proto.NodeUpdateTriggerBundleResult{}, err
	}
	return res, nil
}

// replacementProcessReady reports whether info on peer proves a new node process is running record.Target.
// For deploys that began on a session_host_v1 predecessor (record.SessionHost), readiness requires strict
// verification of node.info.handover (counts, manifest digests, identifier sets and generation + 1).
// For deploys that began on a pre-session_host_v1 predecessor (!record.SessionHost), readiness routes through
// legacyReplacementProcessReady, which bridges upgrades to a session_host_v1 successor without requiring a
// handover snapshot the predecessor never wrote.
func replacementProcessReady(info proto.NodeInfo, record *nodeDeployRecord, commitPeer, peer *rpc.Peer, preVersion string) bool {
	if record == nil || record.Target == "" || info.Version == "" || info.Version != record.Target {
		return false
	}
	if isSessionHostDeploy(record) {
		return verifySessionHostHandover(info, record) == nil
	}
	return legacyReplacementProcessReady(info, record, commitPeer, peer, preVersion)
}

func isSessionHostDeploy(record *nodeDeployRecord) bool {
	return record != nil && record.SessionHost
}

// observedHandoverGeneration derives the strict +1 generation expectation only when a prior
// handover generation was actually observed on the running node. After a cold start (or before
// the first handover), node.info.handover is absent and the disk store may already be at N > 0,
// so expectedGen stays 0 and verification binds to generation >= 1 + matching update_id instead.
func observedHandoverGeneration(info proto.NodeInfo) (prevGen, expectedGen uint64) {
	if info.Handover != nil && info.Handover.Generation > 0 && info.Handover.Outcome != sessionhost.OutcomeRollbackFailed {
		return info.Handover.Generation, info.Handover.Generation + 1
	}
	return 0, 0
}

func expectedHandoverGeneration(record *nodeDeployRecord) uint64 {
	if record == nil || !record.SessionHost {
		return 0
	}
	if record.ExpectedGeneration > 0 {
		return record.ExpectedGeneration
	}
	if record.PreviousGeneration > 0 {
		return record.PreviousGeneration + 1
	}
	return 0
}

func samePreviousInstance(info proto.NodeInfo, record nodeDeployRecord) bool {
	if record.PreviousInstance == "" {
		return false
	}
	return info.Instance.Valid() && info.Instance.ID == record.PreviousInstance
}

func validHandoverDigest(d string) bool {
	hexPart, ok := strings.CutPrefix(d, sessionhost.DigestPrefix)
	if !ok || len(hexPart) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(hexPart)
	return err == nil
}

// handoverDeployError carries structured verification failure detail behind deploy_error
// while keeping proto.Machine.DeployError a backward-compatible string.
type handoverDeployError struct {
	code               string
	expectedGeneration uint64
	report             sessionhost.Report
	hasReport          bool
	terminal           bool
}

type handoverErrorPayload struct {
	Code               string               `json:"code"`
	UpdateID           sessionhost.UpdateID `json:"update_id,omitempty"`
	Generation         uint64               `json:"generation"`
	ExpectedGeneration uint64               `json:"expected_generation"`
	Before             int                  `json:"before"`
	Reattached         int                  `json:"reattached"`
	Finished           int                  `json:"finished"`
	DigestBefore       string               `json:"digest_before"`
	DigestAfter        string               `json:"digest_after"`
	Missing            []sessionhost.ConvID `json:"missing"`
	Unexpected         []sessionhost.ConvID `json:"unexpected"`
	Outcome            sessionhost.Outcome  `json:"outcome"`
	FailedStage        sessionhost.Stage    `json:"failed_stage,omitempty"`
	Cause              string               `json:"cause,omitempty"`
	RollbackCause      string               `json:"rollback_cause,omitempty"`
}

func sortedConvIDs(ids []sessionhost.ConvID) []sessionhost.ConvID {
	if len(ids) == 0 {
		return []sessionhost.ConvID{}
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func (e *handoverDeployError) Error() string {
	p := handoverErrorPayload{
		Code:               e.code,
		UpdateID:           e.report.Update,
		Generation:         e.report.Generation,
		ExpectedGeneration: e.expectedGeneration,
		Before:             e.report.Before,
		Reattached:         e.report.Reattached,
		Finished:           e.report.Finished,
		DigestBefore:       e.report.DigestBefore,
		DigestAfter:        e.report.DigestAfter,
		Missing:            sortedConvIDs(e.report.Missing),
		Unexpected:         sortedConvIDs(e.report.Unexpected),
		Outcome:            e.report.Outcome,
		FailedStage:        e.report.FailedStage,
		Cause:              e.report.Cause,
		RollbackCause:      e.report.RollbackCause,
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "handover_verify_failed: " + e.code
	}
	return "handover_verify_failed: " + string(raw)
}

// verifySessionHostHandover validates node.info.handover against the strict session_host_v1
// confirmation invariants: capability retained, new valid instance, committed outcome,
// generation strictly +1, identical valid manifest digests, empty missing/unexpected ID sets,
// and before == reattached + finished. Returns nil only when all invariants hold.
func verifySessionHostHandover(info proto.NodeInfo, record *nodeDeployRecord) *handoverDeployError {
	expectedGen := expectedHandoverGeneration(record)
	var rep sessionhost.Report
	hasReport := info.Handover != nil
	if hasReport {
		rep = *info.Handover
	}
	makeErr := func(code string, terminal bool, fallbackCause string) *handoverDeployError {
		r := rep
		if r.Cause == "" && fallbackCause != "" {
			r.Cause = fallbackCause
		}
		if r.Update == "" && code != "update_id_mismatch" && record != nil && record.TransactionID != "" {
			r.Update = sessionhost.UpdateID(record.TransactionID)
		}
		return &handoverDeployError{
			code:               code,
			expectedGeneration: expectedGen,
			report:             r,
			hasReport:          hasReport,
			terminal:           terminal,
		}
	}

	// Fast-path: a terminal non-committed report explicitly bound to this transaction ID
	// (such as freeze refusal or an in-place rollback) surfaces immediately even on the old instance.
	txMatches := hasReport && record != nil && record.TransactionID != "" && rep.Update != "" && string(rep.Update) == record.TransactionID
	if txMatches && rep.Outcome != "" && rep.Outcome != sessionhost.OutcomeCommitted {
		return makeErr("outcome_not_committed", true, fmt.Sprintf("handover outcome %q is not committed", rep.Outcome))
	}

	if !nodeHas(info, nodeproto.SessionHost) {
		replaced := record != nil && record.Target != "" && info.Version == record.Target && !samePreviousInstance(info, *record)
		return makeErr("capability_missing", replaced, "node omitted session_host_v1 capability")
	}

	if !info.Instance.Valid() {
		return makeErr("instance_missing", false, "node.info.instance is missing or invalid")
	}
	if record != nil && record.PreviousInstance != "" && info.Instance.ID == record.PreviousInstance {
		return makeErr("instance_unchanged", false, "node process instance did not change")
	}

	if !hasReport {
		return makeErr("handover_missing", false, "node.info.handover is missing")
	}

	if record != nil && record.TransactionID != "" && rep.Update != "" && string(rep.Update) != record.TransactionID {
		if record.PreviousGeneration > 0 && rep.Generation <= record.PreviousGeneration {
			return makeErr("generation_mismatch", false, fmt.Sprintf("waiting for generation %d (still seeing previous update %q at generation %d)", expectedGen, rep.Update, rep.Generation))
		}
		return makeErr("update_id_mismatch", true, fmt.Sprintf("handover update_id %q does not match transaction %q", rep.Update, record.TransactionID))
	}

	if record != nil && record.SessionHost && !txMatches && record.PreviousGeneration > 0 && rep.Generation > 0 && rep.Generation <= record.PreviousGeneration {
		return makeErr("generation_mismatch", false, fmt.Sprintf("handover generation %d has not advanced to expected %d", rep.Generation, expectedGen))
	}

	if rep.Outcome == "" {
		return makeErr("outcome_not_committed", false, "handover outcome is empty")
	}
	if rep.Outcome != sessionhost.OutcomeCommitted {
		return makeErr("outcome_not_committed", true, fmt.Sprintf("handover outcome %q is not committed", rep.Outcome))
	}

	if expectedGen > 0 {
		if rep.Generation != expectedGen {
			terminal := rep.Generation > expectedGen || rep.Generation == 0 || txMatches
			return makeErr("generation_mismatch", terminal, fmt.Sprintf("handover generation %d != expected %d", rep.Generation, expectedGen))
		}
	} else {
		if rep.Generation == 0 {
			return makeErr("generation_mismatch", true, "handover generation must be >= 1")
		}
		if record != nil && record.TransactionID != "" && string(rep.Update) != record.TransactionID {
			return makeErr("update_id_mismatch", true, fmt.Sprintf("handover update_id %q does not match transaction %q", rep.Update, record.TransactionID))
		}
	}

	if rep.DigestBefore == "" || rep.DigestAfter == "" {
		return makeErr("digest_missing", true, "handover digest_before or digest_after is empty")
	}
	if !validHandoverDigest(rep.DigestBefore) || !validHandoverDigest(rep.DigestAfter) {
		return makeErr("digest_invalid", true, "handover digest must use sha256:<64 hex>")
	}
	if rep.DigestBefore != rep.DigestAfter {
		return makeErr("digest_mismatch", true, fmt.Sprintf("handover digest mismatch: before %s != after %s", rep.DigestBefore, rep.DigestAfter))
	}

	if len(rep.Missing) > 0 {
		return makeErr("sessions_missing", true, fmt.Sprintf("handover missing %d session(s)", len(rep.Missing)))
	}
	if len(rep.Unexpected) > 0 {
		return makeErr("sessions_unexpected", true, fmt.Sprintf("handover reported %d unexpected session(s)", len(rep.Unexpected)))
	}

	if rep.Before < 0 || rep.Reattached < 0 || rep.Finished < 0 || rep.Before != rep.Reattached+rep.Finished {
		return makeErr("count_mismatch", true, fmt.Sprintf("handover count mismatch: before=%d reattached=%d finished=%d", rep.Before, rep.Reattached, rep.Finished))
	}

	return nil
}

func sessionHostTimeoutError(info proto.NodeInfo, online bool, record *nodeDeployRecord, lastConfirmErr error) error {
	expectedGen := expectedHandoverGeneration(record)
	var rep sessionhost.Report
	hasReport := info.Handover != nil
	if hasReport {
		rep = *info.Handover
	}
	if rep.Update == "" && record != nil && record.TransactionID != "" {
		rep.Update = sessionhost.UpdateID(record.TransactionID)
	}
	if !online {
		if rep.Cause == "" {
			rep.Cause = "node did not reconnect before handover confirmation timed out"
		}
		return &handoverDeployError{
			code:               "node_offline",
			expectedGeneration: expectedGen,
			report:             rep,
			hasReport:          hasReport,
			terminal:           true,
		}
	}
	if record != nil && record.Target != "" && info.Version != record.Target {
		if rep.Cause == "" {
			rep.Cause = fmt.Sprintf("node version %q did not match target %q before confirmation timed out", info.Version, record.Target)
		}
		return &handoverDeployError{
			code:               "version_mismatch",
			expectedGeneration: expectedGen,
			report:             rep,
			hasReport:          hasReport,
			terminal:           true,
		}
	}
	if verr := verifySessionHostHandover(info, record); verr != nil {
		return verr
	}
	if rep.Cause == "" {
		if lastConfirmErr != nil {
			rep.Cause = fmt.Sprintf("node.update.confirm failed before confirmation timed out: %v", lastConfirmErr)
		} else {
			rep.Cause = "node.update.confirm did not succeed before confirmation timed out"
		}
	}
	return &handoverDeployError{
		code:               "confirm_timeout",
		expectedGeneration: expectedGen,
		report:             rep,
		hasReport:          hasReport,
		terminal:           true,
	}
}
