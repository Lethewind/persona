package resident

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EnvNodeManagerEpochMode selects observe (default) vs enforce behavior when a stale manager
// sends a non-read-only RPC to this node.
const EnvNodeManagerEpochMode = "PERSONA_NODE_MANAGER_EPOCH_MODE"

// DefaultManagerScope is the isolation scope used when a manager omits ManagerScope.
const DefaultManagerScope = "assistant"

const (
	managerEpochLogEvery  = time.Minute
	maxManagerScopeBytes  = 128
	maxManagerEpochScopes = 64
)

// ManagerEpochMode controls whether the node observes (counts/logs) or enforces stale manager epochs.
type ManagerEpochMode struct{ name string }

var (
	ManagerEpochModeObserve = ManagerEpochMode{name: "observe"}
	ManagerEpochModeEnforce = ManagerEpochMode{name: "enforce"}
)

func (m ManagerEpochMode) String() string {
	if m.name == "" {
		return ManagerEpochModeObserve.name
	}
	return m.name
}

func (m ManagerEpochMode) IsEnforce() bool { return m.name == ManagerEpochModeEnforce.name }
func (m ManagerEpochMode) IsObserve() bool { return !m.IsEnforce() }

// ParseManagerEpochMode enables enforce only on explicit case-insensitive "enforce"; all else observes.
func ParseManagerEpochMode(raw string) ManagerEpochMode {
	if strings.EqualFold(strings.TrimSpace(raw), ManagerEpochModeEnforce.name) {
		return ManagerEpochModeEnforce
	}
	return ManagerEpochModeObserve
}

// ManagerEpochModeFromEnv reads PERSONA_NODE_MANAGER_EPOCH_MODE, defaulting to ManagerEpochModeObserve.
func ManagerEpochModeFromEnv() ManagerEpochMode {
	return ParseManagerEpochMode(os.Getenv(EnvNodeManagerEpochMode))
}

// ManagerEpochStats summarizes node-side manager_epoch fence observations and rejections.
type ManagerEpochStats struct {
	mode               ManagerEpochMode
	observedStaleTotal int64
	enforcedStaleTotal int64
	readOnlyAllowed    int64
}

func (s ManagerEpochStats) Mode() ManagerEpochMode    { return s.mode }
func (s ManagerEpochStats) ObservedStaleTotal() int64 { return s.observedStaleTotal }
func (s ManagerEpochStats) EnforcedStaleTotal() int64 { return s.enforcedStaleTotal }
func (s ManagerEpochStats) ReadOnlyAllowed() int64    { return s.readOnlyAllowed }

// ConnEpoch holds one L2 Node connection's negotiated manager scope and handshake epoch.
type ConnEpoch struct {
	mu    sync.Mutex
	scope string
	epoch int64
}

func (c *ConnEpoch) set(scope string, epoch int64) string {
	trimmed := strings.TrimSpace(scope)
	if c == nil {
		return normalizeManagerScope(trimmed)
	}
	c.mu.Lock()
	if trimmed != "" {
		c.scope = normalizeManagerScope(trimmed)
	} else if c.scope == "" {
		c.scope = DefaultManagerScope
	}
	effectiveScope := c.scope
	if epoch > c.epoch {
		c.epoch = epoch
	}
	c.mu.Unlock()
	return effectiveScope
}

func (c *ConnEpoch) get() (string, int64) {
	if c == nil {
		return DefaultManagerScope, 0
	}
	c.mu.Lock()
	scope, epoch := c.scope, c.epoch
	c.mu.Unlock()
	return normalizeManagerScope(scope), epoch
}

func normalizeManagerScope(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return DefaultManagerScope
	}
	if len(scope) > maxManagerScopeBytes {
		scope = scope[:maxManagerScopeBytes]
	}
	return scope
}

// readOnlyManagerEpochMethods is the explicit allowlist of read-only / liveness / diagnostic
// methods permitted even when a caller carries a stale manager epoch.
//
// W5-1 Forward Hook #8: "manager.handover" is EXPLICITLY EXCLUDED from this whitelist and
// MUST fail closed under stale manager epochs.
var readOnlyManagerEpochMethods = map[string]bool{
	"ping":                          true,
	"node.info":                     true,
	nodeproto.MethodDebugTraceQuery: true,
	"telemetry.spans":               true,
	"sessions.list":                 true,
	"sessions.history":              true,
	"sessions.exists":               true,
	"sessions.search":               true,
	"session.items":                 true,
	"session.item":                  true,
	"session.image":                 true,
	"session.skills":                true,
	"session.echo_status":           true,
	"herdr.server.status":           true,
	"herdr.sessions.list":           true,
	"launchers.list":                true,
	"launchers.models":              true,
	"start.status":                  true,
	"node.doctor":                   true,
	"machine.diagnose":              true,
	"machine.storage.usage":         true,
	"fs.list":                       true,
	"fs.read":                       true,
	"fs.stat":                       true,
	"fs.task.list":                  true,
	"file.read":                     true,
	"task.workspace.capabilities":   true,
	"update.inventory":              true,
	"usage.windows":                 true,
	"agentbot.roster":               true,
	"agentbot.items":                true,
	"agentbot.describe":             true,
	"agentbot.history":              true,
	"clipboard.get":                 true,
	"preview.servers":               true,
	"assistant.segment.check":       true,
	"assistant.segment.receipt":     true,
}

// IsReadOnlyManagerEpochMethod reports whether method is explicitly allowlisted as read-only
// under a stale manager epoch. All write, exec, control, and unknown methods — including
// "manager.handover" (W5-1 Forward Hook #8) — return false (fail-closed).
func IsReadOnlyManagerEpochMethod(method string) bool {
	if method == "manager.handover" || strings.HasPrefix(method, "manager.handover.") {
		return false
	}
	if devicewire.IsReadCallMethod(method) {
		return true
	}
	return readOnlyManagerEpochMethods[method]
}

// NeedsSwitchAdmission runs before aliases are rewritten. Only known reads and the
// idle handshake may bypass admission, so new work methods default to guarded.
func NeedsSwitchAdmission(method string) bool {
	return method != nodeproto.MethodUpdateCheckIdle && !IsReadOnlyManagerEpochMethod(method)
}

// IsHeadlessReloadMethod reports whether method starts or warms a headless assistant turn
// gated by resident reload handoff.
func IsHeadlessReloadMethod(method string) bool {
	return method == "assistant.send" || method == "assistant.segment.prepare" ||
		method == "assistant.warm" || method == assistantwire.DeviceChannelStart
}

// ApplyManagerFeatures latches the manager's advertised handshake features once per Node.
func ApplyManagerFeatures(
	features []string,
	once *sync.Once,
	toolVisibility, netTunnel, routeLeases, listPatch, goalWait *atomic.Bool,
) {
	if len(features) == 0 || once == nil {
		return
	}
	once.Do(func() {
		toolVisibility.Store(slices.Contains(features, nodeproto.ToolVisibility))
		netTunnel.Store(slices.Contains(features, nodeproto.NetTunnel))
		routeLeases.Store(slices.Contains(features, nodeproto.SessionRouteLeases))
		listPatch.Store(slices.Contains(features, nodeproto.SessionListPatch))
		goalWait.Store(slices.Contains(features, assistantwire.NodeGoalWait))
	})
}

type managerEpochsDisk struct {
	Scopes map[string]int64 `json:"scopes"`
}

// ManagerEpochFence is the L1 cross-reconnect receiving fence owned by Resident.
// It tracks the highest observed manager writer epoch per scope, persists advances
// atomically to manager-epochs.json (0600), and rejects non-read-only RPCs from stale epochs.
type ManagerEpochFence struct {
	mu           sync.Mutex
	persistMu    sync.Mutex
	highest      map[string]int64
	persistPath  string
	modeOverride ManagerEpochMode
	hasMode      bool
	logf         func(string, ...any)
	nowFn        func() time.Time
	lastLogAt    map[string]time.Time

	observedStaleTotal atomic.Int64
	enforcedStaleTotal atomic.Int64
	readOnlyAllowed    atomic.Int64
}

// NewManagerEpochFence creates an L1 ManagerEpochFence with optional sidecar persistence path.
func NewManagerEpochFence(persistPath string) *ManagerEpochFence {
	f := &ManagerEpochFence{
		highest:     map[string]int64{},
		persistPath: persistPath,
		lastLogAt:   map[string]time.Time{},
	}
	if persistPath != "" {
		f.loadLocked()
	}
	return f
}

func (f *ManagerEpochFence) canTrackScopeLocked(norm string) bool {
	if _, exists := f.highest[norm]; exists || norm == DefaultManagerScope {
		return true
	}
	used := len(f.highest)
	if _, hasDefault := f.highest[DefaultManagerScope]; !hasDefault {
		used++ // always reserve room for DefaultManagerScope
	}
	return used < maxManagerEpochScopes
}

func (f *ManagerEpochFence) loadLocked() {
	info, err := os.Lstat(f.persistPath)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	raw, err := os.ReadFile(f.persistPath)
	if err != nil {
		return
	}
	var disk managerEpochsDisk
	if err := json.Unmarshal(raw, &disk); err != nil || len(disk.Scopes) == 0 {
		return
	}
	for scope, epoch := range disk.Scopes {
		if epoch > 0 {
			norm := normalizeManagerScope(scope)
			if !f.canTrackScopeLocked(norm) {
				continue
			}
			if epoch > f.highest[norm] {
				f.highest[norm] = epoch
			}
		}
	}
}

func (f *ManagerEpochFence) persistLatest() {
	f.persistMu.Lock()
	defer f.persistMu.Unlock()
	f.mu.Lock()
	snapshot := make(map[string]int64, len(f.highest))
	for k, v := range f.highest {
		snapshot[k] = v
	}
	f.mu.Unlock()
	f.persistSnapshot(snapshot)
}

func (f *ManagerEpochFence) persistSnapshot(scopes map[string]int64) {
	if f.persistPath == "" {
		return
	}
	raw, err := json.Marshal(managerEpochsDisk{Scopes: scopes})
	if err != nil {
		return
	}
	dir := filepath.Dir(f.persistPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".manager-epochs-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, f.persistPath); err == nil {
		cleanup = false
	}
}

// SetMode pins observe/enforce mode on f, overriding PERSONA_NODE_MANAGER_EPOCH_MODE.
func (f *ManagerEpochFence) SetMode(mode ManagerEpochMode) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.modeOverride = mode
	f.hasMode = true
	f.mu.Unlock()
}

// SetLogf configures the logger for rate-limited observe-mode stale-manager warnings.
func (f *ManagerEpochFence) SetLogf(fn func(string, ...any)) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.logf = fn
	f.mu.Unlock()
}

func (f *ManagerEpochFence) effectiveModeLocked() ManagerEpochMode {
	if f.hasMode {
		return f.modeOverride
	}
	return ManagerEpochModeFromEnv()
}

// Highest returns the highest observed manager epoch for scope (0 if none).
func (f *ManagerEpochFence) Highest(scope string) int64 {
	if f == nil {
		return 0
	}
	norm := normalizeManagerScope(scope)
	f.mu.Lock()
	high := f.highest[norm]
	f.mu.Unlock()
	return high
}

// Observe advances scope's high-water mark when epoch > highest[scope] and persists atomically.
func (f *ManagerEpochFence) Observe(scope string, epoch int64) int64 {
	if f == nil {
		return 0
	}
	norm := normalizeManagerScope(scope)
	advanced := false
	f.mu.Lock()
	if epoch > f.highest[norm] && f.canTrackScopeLocked(norm) {
		f.highest[norm] = epoch
		advanced = f.persistPath != ""
	}
	high := f.highest[norm]
	f.mu.Unlock()
	if advanced {
		f.persistLatest()
	}
	return high
}

// NoteHandshake records node.info's ManagerScope and ManagerEpoch (falling back to frameEpoch)
// on the L2 connection state and advances the L1 high-water mark if strictly newer.
func (f *ManagerEpochFence) NoteHandshake(conn *ConnEpoch, scope string, queryEpoch, frameEpoch int64) {
	epoch := queryEpoch
	if epoch <= 0 {
		epoch = frameEpoch
	}
	effectiveScope := conn.set(scope, epoch)
	if f != nil && epoch > 0 {
		f.Observe(effectiveScope, epoch)
	}
}

// CheckRPC enforces or observes manager epoch fencing for one incoming RPC method.
// N-1 callers (effective <= 0) pass unconditionally. When effective < highest[scope],
// only IsReadOnlyManagerEpochMethod(method) passes; all other methods fail closed.
func (f *ManagerEpochFence) CheckRPC(ctx context.Context, conn *ConnEpoch, method string) error {
	if f == nil || method == "node.info" {
		return nil // node.info is read-only and binds (scope, epoch) in NoteHandshake
	}
	scope, connEpoch := conn.get()
	effective := rpc.CallerEpoch(ctx)
	if effective <= 0 {
		effective = connEpoch
	}
	if effective <= 0 {
		return nil // N-1 manager or unleased connection
	}
	high := f.Observe(scope, effective)
	if effective >= high {
		return nil
	}
	if IsReadOnlyManagerEpochMethod(method) {
		f.readOnlyAllowed.Add(1)
		return nil
	}
	f.mu.Lock()
	mode := f.effectiveModeLocked()
	f.mu.Unlock()
	if mode.IsEnforce() {
		f.enforcedStaleTotal.Add(1)
		return &rpc.Error{
			Code:    nodeproto.CodeStaleManagerEpoch,
			Message: fmt.Sprintf("stale manager epoch %d < %d for scope %s on %s", effective, high, scope, method),
		}
	}
	f.observedStaleTotal.Add(1)
	f.logObservedStale(scope, method, effective, high)
	return nil
}

func (f *ManagerEpochFence) logObservedStale(scope, method string, effective, high int64) {
	now := time.Now()
	f.mu.Lock()
	if f.nowFn != nil {
		now = f.nowFn()
	}
	logKey := scope
	if _, exists := f.lastLogAt[logKey]; !exists && len(f.lastLogAt) >= maxManagerEpochScopes {
		for k, ts := range f.lastLogAt {
			if now.Sub(ts) >= managerEpochLogEvery {
				delete(f.lastLogAt, k)
			}
		}
		if len(f.lastLogAt) >= maxManagerEpochScopes {
			logKey = DefaultManagerScope
		}
	}
	if last := f.lastLogAt[logKey]; !last.IsZero() && now.Sub(last) < managerEpochLogEvery {
		f.mu.Unlock()
		return
	}
	f.lastLogAt[logKey] = now
	logf := f.logf
	f.mu.Unlock()
	if logf == nil {
		logf = log.Printf
	}
	logf("node manager epoch fence [observe]: stale manager scope=%s method=%s epoch=%d highest=%d (observed_stale_total=%d)",
		scope, method, effective, high, f.observedStaleTotal.Load())
}

// Stats returns a point-in-time snapshot of node manager_epoch fence counters.
func (f *ManagerEpochFence) Stats() ManagerEpochStats {
	if f == nil {
		return ManagerEpochStats{mode: ManagerEpochModeFromEnv()}
	}
	f.mu.Lock()
	mode := f.effectiveModeLocked()
	f.mu.Unlock()
	return ManagerEpochStats{
		mode:               mode,
		observedStaleTotal: f.observedStaleTotal.Load(),
		enforcedStaleTotal: f.enforcedStaleTotal.Load(),
		readOnlyAllowed:    f.readOnlyAllowed.Load(),
	}
}
