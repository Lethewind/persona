package extmgr

// Plugins' programs on computers (docs/plans/plan-extensions.md "7", #1830): the hub keeps what should run where (the
// plugin's switch, configuration and the machines picked in its node.machines field) and makes each machine so —
// when it connects, when the plugin changes, and by renewing the leases every 10 minutes. Nothing is queued for a
// machine that is away: it is brought in line when it is back. The node runs them (node/plugins.go).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// extensionLease is how long a machine keeps a plugin's program running without hearing from the hub
	// (plan "Decisions"), renewed every extensionLeaseEvery.
	extensionLease      = 30 * time.Minute
	extensionLeaseEvery = 10 * time.Minute
	// extensionLeaseFanOut machines are renewed at once, each within extensionRenewTimeout; the readiness the round
	// reads again after a change is bounded by extensionReadinessWait (#18578).
	extensionLeaseFanOut   = 4
	extensionRenewTimeout  = 10 * time.Second
	extensionReadinessWait = 3 * time.Second
	// extensionNodeOutdated is a machine whose node cannot run plugins' programs (older than #1830).
	extensionNodeOutdated = "outdated"
	extensionNodeOffline  = "offline"
)

// extensionNodes is what the hub knows of plugins' programs on machines.
type extensionNodes struct {
	mu sync.Mutex
	// states: plugin id → machine id → how it is there (what the apps show).
	states map[string]map[string]proto.PluginNodeState
	// grants: last lease deadline on known readiness. Withdrawal retires it with the state.
	grants map[string]map[string]time.Time
	// packages: "<id>/<version>/<platform>" → the package file sent to machines of that platform.
	packages map[string]nodePackage
	// pkgLocks holds the build locks for keys with active or waiting builders.
	pkgLocks map[string]*pkgLockEntry
	// syncing: one sync at a time per machine.
	syncing map[string]*sync.Mutex
}

type nodePackage struct {
	file, digest string
	size         int64
	source       *extension.Manifest
	epoch        uint64 // development reloads can keep the same manifest and version
}

type pkgLockEntry struct {
	mu   sync.Mutex
	refs int // Includes waiters and is guarded by extensionNodes.mu.
}

func (pn *extensionNodes) lockPkgBuild(key string) func() {
	pn.mu.Lock()
	if pn.pkgLocks == nil {
		pn.pkgLocks = map[string]*pkgLockEntry{}
	}
	e := pn.pkgLocks[key]
	if e == nil {
		e = &pkgLockEntry{}
		pn.pkgLocks[key] = e
	}
	e.refs++
	pn.mu.Unlock()

	// A builder can acquire pn.mu while holding the build lock.
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		pn.mu.Lock()
		e.refs--
		if e.refs == 0 && pn.pkgLocks[key] == e {
			delete(pn.pkgLocks, key)
		}
		pn.mu.Unlock()
	}
}

func (pn *extensionNodes) lock(machine string) *sync.Mutex {
	pn.mu.Lock()
	defer pn.mu.Unlock()
	if pn.syncing == nil {
		pn.syncing = map[string]*sync.Mutex{}
	}
	l := pn.syncing[machine]
	if l == nil {
		l = &sync.Mutex{}
		pn.syncing[machine] = l
	}
	return l
}

// keepNodeState records st of plugin id's program on machine while id is installed in version (in any version when
// version is ""). That is decided under the lock drop takes once the registry has changed, so a sync that read the
// registry before an upgrade or an uninstall, or a machine's late word, either wrote before drop (which removes it) or
// is not kept: no state of a version that is gone stays behind.
func (ps *extensions) keepNodeState(id, version, machine string, st proto.PluginNodeState) {
	pn := &ps.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	ps.keepNodeStateLocked(id, version, machine, st)
}

func (ps *extensions) keepNodeStateLocked(id, version, machine string, st proto.PluginNodeState) {
	current := ps.reg.SnapshotExact(id)
	if !nodeRevisionActive(current, st.Revision) || version != "" && current.Record.Version != version {
		return
	}
	if id == imessageExtensionID {
		if imessageRowPickedMac(current) != machine {
			return
		}
		if st.State == "lease_expired" && ps.nodes.states[id][machine].State != st.State {
			ps.h.imessageArchive.rotate()
		}
	}
	ps.nodes.set(id, machine, st)
}

// set records st; pn.mu is held.
func (pn *extensionNodes) set(pluginID, machine string, st proto.PluginNodeState) {
	if pn.states == nil {
		pn.states = map[string]map[string]proto.PluginNodeState{}
	}
	if pn.states[pluginID] == nil {
		pn.states[pluginID] = map[string]proto.PluginNodeState{}
	}
	pn.states[pluginID][machine] = st
}

// forgetNodeState removes this machine's state and states no longer selected.
// Read the current selection under nodes.mu: an old sync snapshot must not prune
// another machine's state recorded after a configuration change.
func (ps *extensions) forgetNodeState(pluginID, machine string) {
	pn := &ps.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	delete(pn.grants[pluginID], machine)
	keep := ps.nodeMachines(ps.reg.SnapshotExact(pluginID))
	for m := range pn.states[pluginID] {
		if m == machine || !slices.Contains(keep, m) {
			delete(pn.states[pluginID], m)
			delete(pn.grants[pluginID], m)
		}
	}
}

// drop forgets what the hub keeps of plugin id's program on computers that is no longer installed: every package but
// keepVersion's (cached and on disk under root/node-packages), and, when id is gone (keepVersion ""), its machine
// states. Package files are matched as exactly <id>-<version>-<platform>.tgz, so an id that this one prefixes keeps
// its own.
func (ps *extensions) dropNodePackages(id string) {
	pn := &ps.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	var keepVersion string
	if p := ps.reg.SnapshotExact(id); p != nil {
		keepVersion = p.Record.Version
	}
	if keepVersion == "" {
		delete(pn.states, id)
		delete(pn.grants, id)
	}
	for key, pkg := range pn.packages {
		rest, ok := strings.CutPrefix(key, id+"/")
		if !ok {
			continue
		}
		if version, _, _ := strings.Cut(rest, "/"); version != keepVersion {
			delete(pn.packages, key)
			_ = os.Remove(pkg.file)
		}
	}
	// Files made before the hub last started are not in the cache.
	dir := filepath.Join(ps.root, "node-packages")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if version, ok := nodePackageVersion(e.Name(), id); ok && version != keepVersion {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// nodePackageVersion is the version of a package file named <id>-<version>-<os>-<arch>.tgz (nodePackage) of plugin
// id. An id never has a dot and a version has one before any dash, so another id that id prefixes never matches.
func nodePackageVersion(name, id string) (string, bool) {
	rest, ok := strings.CutPrefix(name, id+"-")
	if !ok {
		return "", false
	}
	rest, ok = strings.CutSuffix(rest, ".tgz")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "-")
	if len(parts) < 3 {
		return "", false
	}
	version := strings.Join(parts[:len(parts)-2], "-")
	if _, err := extension.ParseVersion(version); err != nil {
		return "", false
	}
	return version, true
}

// errNodeVersionGone: the version a sync read is not installed any more (it was upgraded or uninstalled meanwhile).
// The sync after the change brings the machine in line, so it is not a plugin's error to log.
var errNodeVersionGone = errors.New("this version of the extension is not installed any more")

// ExtensionNodeView is a plugin's program on one machine, as the apps show it.
type ExtensionNodeView struct {
	MachineID string `json:"machine_id"`
	Version   string `json:"version,omitempty"`
	State     string `json:"state"` // running | starting | stopped | error | missing | lease_expired | offline | outdated
	Error     string `json:"error,omitempty"`
}

// ExtensionNodeStatusView summarizes a node program's state across the machines it runs on, so the apps can show one
// aggregated line ("Running on 2 machines") without re-deriving the rule from the per-machine rows. Abnormal counts
// the states that need the user's attention: error, missing, lease_expired and outdated (an unknown state counts too).
type ExtensionNodeStatusView struct {
	Total    int `json:"total"`
	Running  int `json:"running"`
	Starting int `json:"starting"`
	Stopped  int `json:"stopped"`
	Offline  int `json:"offline"`
	Abnormal int `json:"abnormal"`
}

// nodeStatus aggregates how the plugin's program is across its machines. Its status follows the same vocabulary as
// ExtensionView.Status: running while at least one machine runs it, error when none run and one is abnormal, starting
// when one is starting, stopped otherwise. ok is false without a machine row, in which case the hub's own process
// status stands.
func nodeStatus(nodes []ExtensionNodeView) (status string, summary ExtensionNodeStatusView, ok bool) {
	if len(nodes) == 0 {
		return "", ExtensionNodeStatusView{}, false
	}
	summary.Total = len(nodes)
	for _, n := range nodes {
		switch n.State {
		case "running":
			summary.Running++
		case "starting":
			summary.Starting++
		case "stopped":
			summary.Stopped++
		case extensionNodeOffline:
			summary.Offline++
		default: // error, missing, lease_expired, outdated and anything newer this build does not know
			summary.Abnormal++
		}
	}
	switch {
	case summary.Running > 0:
		status = host.StateRunning
	case summary.Abnormal > 0:
		status = host.StateError
	case summary.Starting > 0:
		status = host.StateStarting
	default:
		status = host.StateStopped
	}
	return status, summary, true
}

// views are plugin id's programs on machines, by machine id.
func (pn *extensionNodes) views(pluginID string) []ExtensionNodeView {
	pn.mu.Lock()
	defer pn.mu.Unlock()
	var out []ExtensionNodeView
	for m, st := range pn.states[pluginID] {
		out = append(out, ExtensionNodeView{MachineID: m, Version: st.Version, State: st.State, Error: st.Error})
	}
	slices.SortFunc(out, func(a, b ExtensionNodeView) int { return strings.Compare(a.MachineID, b.MachineID) })
	return out
}

// nodeMachines are the machines p's program on computers is switched on for (its node.machines field).
func (ps *extensions) nodeMachines(p *extension.Extension) []string {
	if p == nil || p.Manifest.NodeProgram() == nil {
		return nil
	}
	var cfg map[string]json.RawMessage
	_ = json.Unmarshal(ps.reg.Config(p), &cfg)
	var ids []string
	_ = json.Unmarshal(cfg[p.Manifest.Node.Machines], &ids)
	return ids
}

// nodeRunsOn says whether p's program should run on m now: the plugin is on and set up, m is picked, and the program
// has a build for m's platform.
func (ps *extensions) nodeRunsOn(ctx context.Context, p *extension.Extension, m *Machine) bool {
	return ps.nodeSelected(p, m) && len(ps.reg.Missing(ctx, p)) == 0
}

func (ps *extensions) nodeSelected(p *extension.Extension, m *Machine) bool {
	if p.Manifest.NodeProgram() == nil || !p.Record.Enabled || p.Problem != "" || !slices.Contains(ps.nodeMachines(p), m.cfg.ID) {
		return false
	}
	m.mu.Lock()
	goos, goarch := m.info.OS, m.info.Arch
	m.mu.Unlock()
	return p.Manifest.NodeRuns(goos, goarch)
}

// nodePackageEpoch checks the package source independently of runtime settings.
func (ps *extensions) nodePackageEpoch(p *extension.Extension) (uint64, bool) {
	live, epoch := ps.reg.SnapshotExactWithSettingsEpoch(p.Record.ID)
	if live == nil || live.Full != p.Full || live.Dir != p.Dir || live.Record.Version != p.Record.Version {
		return 0, false
	}
	if p.Record.Source == extension.SourceDev {
		return epoch, epoch&1 == 0
	}
	return 0, true
}

// nodePackage is p's package for platform, shared by syncs of the same installed package.
func (ps *extensions) nodePackage(p *extension.Extension, platform string) (nodePackage, error) {
	key := p.Record.ID + "/" + p.Record.Version + "/" + platform
	pn := &ps.nodes
	unlockBuild := pn.lockPkgBuild(key)
	defer unlockBuild()
	pn.mu.Lock()
	epoch, current := ps.nodePackageEpoch(p)
	if !current {
		pn.mu.Unlock()
		return nodePackage{}, errNodeVersionGone
	}
	if pkg, ok := pn.packages[key]; ok && pkg.source == p.Full && pkg.epoch == epoch {
		if _, err := os.Stat(pkg.file); err == nil {
			pn.mu.Unlock()
			return pkg, nil
		}
	}
	pn.mu.Unlock()
	dir := filepath.Join(ps.root, "node-packages")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nodePackage{}, err
	}
	file := filepath.Join(dir, p.Record.ID+"-"+p.Record.Version+"-"+platform+".tgz")
	tmpFile, err := os.CreateTemp(dir, p.Record.ID+"-"+p.Record.Version+"-"+platform+".*.tmp")
	if err != nil {
		return nodePackage{}, err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	_ = tmpFile.Close()
	digest, size, err := extension.NodePackageFile(p.Manifest, p.Dir, platform, tmpPath)
	if err != nil {
		if now, current := ps.nodePackageEpoch(p); !current || now != epoch {
			return nodePackage{}, errNodeVersionGone
		}
		return nodePackage{}, err
	}
	pn.mu.Lock()
	defer pn.mu.Unlock()
	// Check ownership before rename while cleanup is excluded. A retired builder must never overwrite a live file.
	if now, current := ps.nodePackageEpoch(p); !current || now != epoch {
		return nodePackage{}, errNodeVersionGone
	}
	if err := os.Rename(tmpPath, file); err != nil {
		return nodePackage{}, err
	}
	pkg := nodePackage{file: file, digest: digest, size: size, source: p.Full, epoch: epoch}
	if pn.packages == nil {
		pn.packages = map[string]nodePackage{}
	}
	pn.packages[key] = pkg
	return pkg, nil
}

// openNodePackage pins the bytes that produced pkg.digest, even if a reload replaces the path during upload.
func (ps *extensions) openNodePackage(p *extension.Extension, platform string, pkg nodePackage) (*os.File, error) {
	pn := &ps.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	key := p.Record.ID + "/" + p.Record.Version + "/" + platform
	if epoch, current := ps.nodePackageEpoch(p); !current || epoch != pkg.epoch || pn.packages[key] != pkg {
		return nil, errNodeVersionGone
	}
	return os.Open(pkg.file)
}

const nodePackageChunkBytes = 32 << 10

type nodePackageFailure struct {
	retryAt time.Time
	err     error
}

func (m *Machine) nodePackageRetryDue() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	due := false
	for prog, failure := range m.nodePackageFailures {
		if !time.Now().Before(failure.retryAt) {
			delete(m.nodePackageFailures, prog)
			due = true
		}
	}
	return due
}

// putNodePackage sends pkg to m unless it has it.
func putNodePackage(ctx context.Context, m *Machine, prog proto.PluginNodeProgram, pkg nodePackage, open func() (*os.File, error)) (retErr error) {
	var have proto.PluginNodeHave
	if err := m.call(ctx, "plugin.node.have", prog, &have); err != nil {
		return err
	}
	if have.Have {
		m.mu.Lock()
		delete(m.nodePackageFailures, prog)
		m.mu.Unlock()
		return nil
	}
	m.mu.Lock()
	for key, failure := range m.nodePackageFailures {
		if !time.Now().Before(failure.retryAt) {
			delete(m.nodePackageFailures, key)
		}
	}
	failure, delayed := m.nodePackageFailures[prog]
	m.mu.Unlock()
	if delayed {
		return failure.err
	}
	f, err := open()
	if err != nil {
		return err
	}
	defer f.Close()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if retErr == nil {
			delete(m.nodePackageFailures, prog)
			return
		}
		if m.nodePackageFailures == nil {
			m.nodePackageFailures = make(map[proto.PluginNodeProgram]nodePackageFailure)
		}
		m.nodePackageFailures[prog] = nodePackageFailure{retryAt: time.Now().Add(extensionLeaseEvery), err: retErr}
	}()
	var begun struct {
		UploadID string `json:"upload_id"`
	}
	if err := m.call(ctx, "plugin.node.put.begin", proto.PluginNodePutBegin{PluginNodeProgram: prog, Size: pkg.size}, &begun); err != nil {
		return err
	}
	buf := make([]byte, nodePackageChunkBytes)
	var off int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			if err := m.call(ctx, "plugin.node.put.chunk", proto.PluginNodePutChunk{UploadID: proto.PluginNodeUploadID(begun.UploadID), Offset: off, Data: buf[:n]}, nil); err != nil {
				return err
			}
			off += int64(n)
		}
		if rerr != nil {
			break
		}
	}
	return m.call(ctx, "plugin.node.put.commit", map[string]string{"upload_id": begun.UploadID}, nil)
}

// nodeInit is the initialize p's program on a computer gets: the configuration, and only the secrets its manifest
// sends to computers (node.secrets); no hub token (no hub_api on computers, plan "Decisions").
func (ps *extensions) nodeInit(ctx context.Context, p *extension.Extension) (json.RawMessage, error) {
	live := ps.reg.SnapshotExact(p.Record.ID)
	stored, err := ps.reg.Secrets(ctx, p.Record.ID)
	if err != nil {
		return nil, err
	}
	selected := map[string]string{}
	for _, name := range p.Manifest.Node.Secrets {
		if live != nil && live.IsLiveEntrySecret(name) {
			continue // entry secrets are hub-only, even if a fixed declaration has the same flat name
		}
		if v, ok := stored[name]; ok {
			selected[name] = v
		}
	}
	// Resolve only values the node can receive. An unavailable hub-only entry reference must not block node startup.
	secrets, err := ps.resolveStored(ctx, p.Record.ID, selected)
	if err != nil {
		return nil, err
	}
	params := extension.InitializeParams{Hub: extension.HubInfo{ExtensionPoints: extension.PointVersions(), Capabilities: extension.HubCapabilities()},
		Extension: extension.ExtensionInfo{ID: p.Record.ID, Version: p.Record.Version}, Config: ps.reg.Config(p), Secrets: secrets,
		Active: map[string][]string{}}
	if ps.h != nil {
		params.Hub.Build = ps.h.build.Number
		params.Hub.Timezone = ps.h.userWireTZName()
	}
	return json.Marshal(params)
}

// Identity timestamps must match Postgres's microsecond precision before the
// first node bind, or a database reload appears to move the revision backwards.
func extensionIdentityTimestamp(stamp time.Time) int64 {
	return stamp.Truncate(time.Microsecond).UnixNano()
}

func extensionNodeRevision(p *extension.Extension) int64 {
	if p.Record.StorageID == "" {
		return 0
	}
	return extensionIdentityTimestamp(p.Record.UpdatedAt)
}

func extensionNodeIdentity(p *extension.Extension) proto.PluginNodeIdentity {
	return proto.PluginNodeIdentity{ID: proto.PluginNodeExtensionID(p.Record.ID), StorageID: proto.PluginNodeStorageID(p.Record.StorageKey()), Revision: extensionNodeRevision(p), InstalledAt: extensionIdentityTimestamp(p.Record.InstalledAt)}
}

func nodeRevisionActive(p *extension.Extension, revision int64) bool {
	return p != nil && p.Record.Enabled && (extensionNodeRevision(p) == revision || p.Record.StorageID == "" && revision == extensionIdentityTimestamp(p.Record.UpdatedAt))
}

// checkRenameNodeCapabilities runs before the source guard takes its market lock.
// A configured legacy/offline node must not leave the old run active after the
// public identity commits, or require a destructive old-wire sync to retire it.
// A picked machine ID that is not one of the hub's computers (removed, or left
// from before the hub moved) is skipped: the fleet lists offline computers too,
// so no node with that ID can connect, and if one is added again under it,
// syncExtensionNodes never sends an old node a destructive sync (#2510).
// The refusal names the computers to bring online or update.
func (h *Manager) checkRenameNodeCapabilities(ctx context.Context, p *extension.Extension) error {
	if p == nil {
		return i18n.Err("extension-identity.invalid")
	}
	if !p.Record.Enabled || p.Manifest.NodeProgram() == nil {
		return nil
	}
	var unreachable, outdated machineList
	for _, id := range h.extensions.nodeMachines(p) {
		m := h.machineByID(id)
		if m == nil {
			h.logf("extension %s: %s in its computers is not one of the hub's computers; the identity change skips it", p.Record.ID, id)
			continue
		}
		m.mu.Lock()
		name := cmp.Or(m.name(), m.cfg.ID)
		m.mu.Unlock()
		if !m.isOnline() {
			unreachable = append(unreachable, name)
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var capability proto.PluginNodeIdentityReply
		err := m.call(probeCtx, "plugin.node.identity", proto.PluginNodeIdentityRequest{}, &capability)
		cancel()
		switch {
		case err == nil && capability.Supported:
		case err == nil || nodeOutdated(err):
			outdated = append(outdated, name)
		default: // timed out or dropped: not known to be old
			unreachable = append(unreachable, name)
		}
	}
	if len(unreachable) > 0 {
		return i18n.Err("extension-identity.node_unreachable", i18n.Args{"machines": unreachable, "count": len(unreachable)})
	}
	if len(outdated) > 0 {
		return i18n.Err("extension-identity.node_outdated", i18n.Args{"machines": outdated})
	}
	return nil
}

// machineList is computers named in a message, listed the way its language lists things.
type machineList []string

func (l machineList) Text(lang i18n.Lang) string {
	return strings.Join(l, i18n.T(lang, "extension-identity.list_separator"))
}

func (l machineList) Error() string { return l.Text(i18n.Default) }

func commitNodeIdentities(ctx context.Context, m *Machine, slots []proto.PluginNodeIdentity) error {
	var supported proto.PluginNodeIdentityReply
	if err := m.call(ctx, "plugin.node.identity", proto.PluginNodeIdentityRequest{}, &supported); err != nil {
		return err
	}
	if !supported.Supported {
		return errors.New("node does not support extension identity slots")
	}
	return m.call(ctx, "plugin.node.identity", proto.PluginNodeIdentityRequest{Slots: slots}, &supported)
}

func (ps *extensions) nodeSnapshotCurrent(all []*extension.Extension) bool {
	current := ps.reg.List()
	if len(current) != len(all) {
		return false
	}
	for _, p := range all {
		cur := ps.reg.SnapshotExact(p.Record.ID)
		if !sameExtensionRevision(cur, p) || cur.Record.StorageKey() != p.Record.StorageKey() {
			return false
		}
	}
	return true
}

// syncExtensionNodes makes m run what it should of plugins' programs, and nothing else.
func (h *Manager) syncExtensionNodes(ctx context.Context, m *Machine) error {
	ps := h.extensions
	if ps == nil || ps.reg == nil {
		return nil
	}
	l := ps.nodes.lock(m.cfg.ID)
	l.Lock()
	defer l.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute) // a package of 200 MB over a slow link
	defer cancel()
	var programs []proto.PluginNodeProgram
	var installed []string
	var slots []proto.PluginNodeIdentity
	all := ps.reg.Snapshots()
	online := m.isOnline()
	var capability proto.PluginNodeIdentityReply
	if online {
		if err := m.call(ctx, "plugin.node.identity", proto.PluginNodeIdentityRequest{}, &capability); err != nil && !nodeOutdated(err) {
			return nil
		}
	}
	identityAware := capability.Supported
	syncRevision := capability.Revision
	for i, p := range all {
		if capability.Supported && p.Record.Source == extension.SourceInstalled && p.Record.StorageID == "" && slices.ContainsFunc(capability.Slots, func(slot proto.PluginNodeIdentity) bool {
			return slot.ID.String() == p.Record.ID || slot.StorageID.String() == p.Record.StorageKey()
		}) {
			// Fresh reinstall after a previous rename: only the capable node needs a new generation binding.
			// Never mutate the registry or send these fields to a legacy node.
			copy := *p
			copy.Record.StorageID = p.Record.StorageKey()
			p, all[i] = &copy, &copy
		}
		installed = append(installed, p.Record.StorageKey())
		if p.Record.StorageID != "" {
			slots = append(slots, extensionNodeIdentity(p))
			syncRevision = max(syncRevision, extensionNodeRevision(p))
		}
	}
	if !ps.nodeSnapshotCurrent(all) {
		return nil
	}
	if online && len(slots) > 0 {
		if err := commitNodeIdentities(ctx, m, slots); err != nil {
			for _, p := range all {
				if p.Record.StorageID != "" {
					ps.keepNodeState(p.Record.ID, p.Record.Version, m.cfg.ID, proto.PluginNodeState{ID: proto.PluginNodeExtensionID(p.Record.ID), Version: p.Record.Version, Revision: extensionNodeRevision(p), State: extensionNodeOutdated, Error: i18n.T(h.contextLang(ctx), "extension-identity.node_required")})
				}
			}
			return nil // Never send a destructive old-node sync or create a second data directory.
		}
	}
	for _, p := range all {
		if p.Manifest.NodeProgram() == nil { // none, or built in (no package to keep there)
			continue
		}
		if prog := h.syncExtensionNode(ctx, p, m, online); prog != nil {
			programs = append(programs, *prog)
		}
	}
	if !online {
		return nil
	}
	if programs == nil {
		programs = []proto.PluginNodeProgram{}
	}
	var states proto.PluginNodeStates
	// Pre-identity nodes may still support programs. Confirm that before
	// sending a sync, even when the desired set is empty.
	if !identityAware {
		if err := m.call(ctx, "plugin.node.status", nil, &states); err != nil {
			if nodeOutdated(err) {
				return nil
			}
			return err
		}
	}
	if !ps.nodeSnapshotCurrent(all) {
		return nil
	}
	if err := m.call(ctx, "plugin.node.sync", proto.PluginNodeSync{Revision: syncRevision, Programs: programs, Installed: installed, InstalledSlots: slots, Identity: identityAware}, &states); err != nil &&
		!nodeOutdated(err) {
		h.logf("[%s] plugins' programs: %v", m.cfg.ID, err)
		return err
	}
	return nil
}

// syncExtensionNode brings plugin p's program on m in line with p as the sync read it from the registry, and records
// its state there; the program to keep on m, nil for none. p may be out of date by then (an upgrade or an uninstall
// came in the meantime): keepNodeState and nodePackage then keep nothing of it.
func (h *Manager) syncExtensionNode(ctx context.Context, p *extension.Extension, m *Machine, online bool) *proto.PluginNodeProgram {
	ps := h.extensions
	id := p.Record.ID
	if !ps.nodeSelected(p, m) {
		ps.forgetNodeState(id, m.cfg.ID)
		return nil
	}
	if missing, err := ps.reg.MissingWithReadError(ctx, p); err != nil || len(missing) != 0 {
		// A failed read cannot revoke a known lease. Keep just this version
		// through sync, without a start, new secrets or a longer deadline.
		if until, _ := h.leaseGrant(m.cfg.ID, id); err != nil && until.After(h.leaseNow()) {
			return nodeProgram(p, "")
		}
		ps.forgetNodeState(id, m.cfg.ID)
		return nil
	}
	if !online {
		ps.keepNodeState(id, p.Record.Version, m.cfg.ID, proto.PluginNodeState{ID: proto.PluginNodeExtensionID(id), Version: p.Record.Version, Revision: extensionNodeRevision(p), State: extensionNodeOffline})
		return nil
	}
	if builtinNodeHandoff(id) {
		// #16271: a hand-off id's package program starts only for the approved official provider and only on a node
		// that announces builtin_handoffs. A non-official same-id package is never started (its row explains why);
		// an older node keeps its built-in reader and the row shows the existing update-personad state.
		blocked := proto.PluginNodeState{ID: proto.PluginNodeExtensionID(id), Version: p.Record.Version, Revision: extensionNodeRevision(p)}
		switch {
		case !h.approvedIMessageReader(p.Record, p.Manifest):
			blocked.State, blocked.Error = "error", i18n.T(h.contextLang(ctx), "hub-imessage.reader_not_official")
			ps.keepNodeState(id, p.Record.Version, m.cfg.ID, blocked)
			return nil
		case !m.handsOff(id):
			blocked.State, blocked.Error = extensionNodeOutdated, i18n.T(h.contextLang(ctx), "hub-extension_nodes.node_outdated")
			ps.keepNodeState(id, p.Record.Version, m.cfg.ID, blocked)
			return nil
		}
		reader := h.imessageProvider.Load()
		if reader == nil || reader.Machine() != m.cfg.ID || !reader.revision.Equal(p.Record.UpdatedAt) {
			return nil
		}
	}
	st, prog := h.startExtensionNode(ctx, p, m)
	// A state the machine reports after this answer but before this write (a program that stops right after it
	// started) would be overwritten by the answer until the next sync or report. Not observed: of 557 traced sync
	// writes none was such an answer (#13643); a sync asked after a report records a newer state, as it should.
	ps.keepNodeState(id, p.Record.Version, m.cfg.ID, st)
	return prog
}

func nodeProgram(p *extension.Extension, digest string) *proto.PluginNodeProgram {
	return &proto.PluginNodeProgram{ID: proto.PluginNodeExtensionID(p.Record.ID), Version: p.Record.Version, Digest: digest,
		StorageID: proto.PluginNodeStorageID(p.Record.StorageID), Revision: extensionNodeRevision(p)}
}

// startExtensionNode sends m p's package (unless it has it) and starts it; the program to keep there, nil when the node
// cannot run one.
func (h *Manager) startExtensionNode(ctx context.Context, p *extension.Extension, m *Machine) (proto.PluginNodeState, *proto.PluginNodeProgram) {
	ps := h.extensions
	id := p.Record.ID
	st := proto.PluginNodeState{ID: proto.PluginNodeExtensionID(id), Version: p.Record.Version, Revision: extensionNodeRevision(p)}
	if p.Record.StorageID != "" {
		if err := commitNodeIdentities(ctx, m, []proto.PluginNodeIdentity{extensionNodeIdentity(p)}); err != nil {
			st.State, st.Error = extensionNodeOutdated, i18n.T(h.contextLang(ctx), "extension-identity.node_required")
			return st, nil
		}
	}
	m.mu.Lock()
	platform := strings.ToLower(m.info.OS + "-" + m.info.Arch)
	m.mu.Unlock()
	fail := func(err error) (proto.PluginNodeState, *proto.PluginNodeProgram) {
		if nodeOutdated(err) {
			st.State, st.Error = extensionNodeOutdated, i18n.T(h.contextLang(ctx), "hub-extension_nodes.node_outdated")
			return st, nil
		}
		st.State, st.Error = "error", err.Error()
		if !errors.Is(err, errNodeVersionGone) {
			h.logf("[%s] plugin %s: %v", m.cfg.ID, id, err)
		}
		return st, nil
	}
	pkg, err := ps.nodePackage(p, platform)
	if err != nil {
		return fail(err)
	}
	prog := nodeProgram(p, pkg.digest)
	if err := putNodePackage(ctx, m, *prog, pkg, func() (*os.File, error) {
		return ps.openNodePackage(p, platform, pkg)
	}); err != nil {
		return fail(err)
	}
	init, err := ps.nodeInit(ctx, p)
	if err != nil {
		return fail(err)
	}
	if epoch, current := ps.nodePackageEpoch(p); !current || epoch != pkg.epoch || !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
		return fail(errNodeVersionGone)
	}
	n := p.Manifest.Node
	cmd, _ := n.Command.For(platform)
	keep := n.KeepRunning
	if keep == "" {
		keep = extension.KeepLease
	}
	start := proto.PluginNodeStart{ID: proto.PluginNodeExtensionID(id), StorageID: proto.PluginNodeStorageID(p.Record.StorageID), Revision: extensionNodeRevision(p), Name: p.Manifest.Name, Version: p.Record.Version, Command: cmd, Args: n.Args, Env: n.Env,
		RPC: n.SpeaksRPC(), HTTP: n.HTTP, AgentRuntimes: n.Permissions.AgentRuntimes, Keep: keep, LeaseSeconds: int(extensionLease / time.Second), Init: proto.PluginNodeInitPayload(init)}
	granted := h.leaseNow().Add(extensionLease)
	if err := m.call(ctx, "plugin.node.start", start, &st); err != nil {
		st.Version = p.Record.Version
		if !nodeOutdated(err) {
			st.State, st.Error = "error", err.Error()
			return st, prog // keep the package there: the version before it may be running (a rollback)
		}
		return fail(err)
	}
	ps.nodes.mu.Lock()
	if sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
		ps.nodes.grant(id, m.cfg.ID, granted)
	}
	ps.nodes.mu.Unlock()
	return st, prog
}

// nodeOutdated says whether err is a node that does not know plugins' programs (before #1830: its handle answers
// "unknown method plugin.node.have").
func nodeOutdated(err error) bool {
	return err != nil && strings.Contains(err.Error(), "unknown method plugin.node.")
}

// syncExtensionNodesEverywhere brings every machine in line (a plugin was installed, switched, configured, upgraded,
// removed). Machines that are away are brought in line when they connect.
func (h *Manager) syncExtensionNodesEverywhere(ctx context.Context) {
	for _, m := range h.machinesNow() {
		go h.syncExtensionNodes(ctx, m)
	}
}

// extensionLeaseLoop renews the leases of plugins' programs on the machines that run them.
func (h *Manager) extensionLeaseLoop(ctx context.Context) {
	h.lastLeaseRenewAt.Store(h.leaseNow().UnixNano())
	t := time.NewTicker(extensionLeaseEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h.renewExtensionLeases(ctx)
	}
}

// ExtensionLeaseRenewAge returns how long ago the extension lease loop last completed a round
// (0 if the loop has not started yet). Exposed on /api/v1/health/deep (#18578).
func (h *Manager) ExtensionLeaseRenewAge() time.Duration {
	if h == nil {
		return 0
	}
	last := h.lastLeaseRenewAt.Load()
	if last == 0 {
		return 0
	}
	age := h.leaseNow().Sub(time.Unix(0, last))
	if age < 0 {
		return 0
	}
	return age
}

// renewExtensionLeases is one round of extensionLeaseLoop (#18578). Which programs a machine keeps comes from the
// registry's readiness in memory (LeaseReadiness): the round reads the database only when the registry changed since
// that was read, under extensionReadinessWait on the control pool. Readiness it cannot read (a database error) is
// unknown, never "not set up": a program is not stopped for it. Its lease is renewed for what is left of the last
// lease granted on known readiness, and once that has run out, not at all, so a credential revoked meanwhile is not
// kept alive. The machines are renewed extensionLeaseFanOut at a time, each within extensionRenewTimeout: a slow one
// holds up no other.
func (h *Manager) renewExtensionLeases(ctx context.Context) {
	ps := h.extensions
	if ps == nil || ps.reg == nil {
		return
	}
	snaps := ps.reg.Snapshots()
	rctx, cancel := context.WithTimeout(db.Control(ctx), extensionReadinessWait)
	ready, readErr := ps.reg.LeaseReadiness(rctx)
	cancel()
	if readErr != nil {
		h.logf("plugins' leases: readiness unknown, renewing only what was granted: %v", readErr)
	}
	now := h.leaseNow()
	slots := make(chan struct{}, extensionLeaseFanOut)
	var wg sync.WaitGroup
	for _, m := range h.machinesNow() {
		if !m.isOnline() {
			continue
		}
		var known, unknown []string
		var left time.Duration
		for _, p := range snaps {
			id := p.Record.ID
			switch {
			case !ps.nodeSelected(p, m) || readErr == nil && !ready[id]:
				h.forgetLeaseGrant(m.cfg.ID, id)
			case readErr != nil:
				if until, ok := h.leaseGrant(m.cfg.ID, id); ok && until.Sub(now) >= time.Second {
					unknown = append(unknown, id)
					if rest := until.Sub(now); left == 0 || rest < left {
						left = rest
					}
				}
			default:
				known = append(known, id)
			}
		}
		if len(known) == 0 && len(unknown) == 0 {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func(m *Machine) {
			defer wg.Done()
			defer func() { <-slots }()
			h.renewMachineLeases(ctx, m, known, unknown, left, now)
		}(m)
	}
	wg.Wait()
	h.lastLeaseRenewAt.Store(h.leaseNow().UnixNano())
}

// renewMachineLeases renews m's programs: known for a full lease, unknown for left (what is left of their grant).
func (h *Manager) renewMachineLeases(ctx context.Context, m *Machine, known, unknown []string, left time.Duration, now time.Time) {
	renewCtx, cancel := context.WithTimeout(ctx, extensionRenewTimeout)
	defer cancel()
	renew := func(ids []string, lease time.Duration) bool {
		if len(ids) == 0 {
			return false
		}
		typedIDs := make([]proto.PluginNodeExtensionID, len(ids))
		for i, id := range ids {
			typedIDs[i] = proto.PluginNodeExtensionID(id)
		}
		err := m.call(renewCtx, "plugin.node.renew", proto.PluginNodeRenew{IDs: typedIDs, LeaseSeconds: int(lease / time.Second)}, nil)
		if err != nil && !nodeOutdated(err) {
			h.logf("[%s] plugins' leases: %v", m.cfg.ID, err)
			return false
		}
		return err == nil
	}
	// A withdrawal can overtake either the renew or the status reply.
	pending := make(map[string]uint64, len(known))
	for _, id := range known {
		_, pending[id] = h.extensions.reg.SnapshotExactWithSettingsEpoch(id)
	}
	renewed := renew(known, extensionLease)
	renew(unknown, left) // the grant stays what it was: nothing is extended on unknown readiness
	expired := renewed && h.confirmRenewals(renewCtx, m, pending, now)
	if expired || m.nodePackageRetryDue() || h.extensions.machineHasLeaseExpired(m.cfg.ID, known) {
		go h.syncExtensionNodes(ctx, m)
	}
}

// A node acknowledges renew even for an expired run. Only after a gap
// (including a manager restart) ask once for status. A lost reply leaves the
// grant lapsed so the next round retries. Only sync can restart a program.
func (h *Manager) confirmRenewals(ctx context.Context, m *Machine, pending map[string]uint64, now time.Time) bool {
	ps := h.extensions
	pn := &ps.nodes
	// A slow renewal can itself cross the old deadline.
	received := h.leaseNow()
	pn.mu.Lock()
	for id, epoch := range pending {
		if ps.reg.SettingsMoved(id, epoch) {
			delete(pending, id)
		} else if pn.grants[id][m.cfg.ID].After(received) {
			pn.grants[id][m.cfg.ID] = now.Add(extensionLease)
			delete(pending, id)
		}
	}
	pn.mu.Unlock()
	if len(pending) == 0 {
		return false
	}
	var states proto.PluginNodeStates
	if err := m.call(ctx, "plugin.node.status", nil, &states); err != nil {
		return false
	}
	pn.mu.Lock()
	defer pn.mu.Unlock()
	expired := false
	for _, st := range states.Programs {
		id := st.ID.String()
		// Revision zero survives a machine or secret withdrawal on older nodes.
		epoch, requested := pending[id]
		if !requested || ps.reg.SettingsMoved(id, epoch) {
			continue
		}
		p := ps.reg.SnapshotExact(id)
		if !nodeRevisionActive(p, st.Revision) || p.Record.Version != st.Version {
			continue
		}
		switch st.State {
		case "lease_expired":
			if id == imessageExtensionID {
				ps.keepNodeStateLocked(id, st.Version, m.cfg.ID, st)
			}
			expired = true
		case "running", "starting":
			pn.grant(id, m.cfg.ID, now.Add(extensionLease))
		}
	}
	return expired
}

func (ps *extensions) machineHasLeaseExpired(machine string, ids []string) bool {
	if ps == nil {
		return false
	}
	pn := &ps.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	for _, id := range ids {
		if pn.states[id][machine].State == "lease_expired" {
			return true
		}
	}
	return false
}

func (h *Manager) leaseNow() time.Time {
	if h.extensionLeaseNow != nil {
		return h.extensionLeaseNow()
	}
	return time.Now()
}

// grant records the deadline on known readiness. pn.mu is held.
func (pn *extensionNodes) grant(id, machine string, until time.Time) {
	if pn.grants == nil {
		pn.grants = map[string]map[string]time.Time{}
	}
	if pn.grants[id] == nil {
		pn.grants[id] = map[string]time.Time{}
	}
	pn.grants[id][machine] = until
}

func (h *Manager) leaseGrant(machine, id string) (time.Time, bool) {
	pn := &h.extensions.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	until, ok := pn.grants[id][machine]
	return until, ok
}

func (h *Manager) forgetLeaseGrant(machine, id string) {
	pn := &h.extensions.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	delete(pn.grants[id], machine)
}

// startLeaseReadinessRefresh reads the registry's readiness again after a change, so the next lease round answers from
// memory (best effort, bounded, on the control pool).
func (ps *extensions) startLeaseReadinessRefresh(base context.Context) {
	// Capture the current registry before starting the worker, even when a fixture replaces it right after attach.
	ps.mu.Lock()
	reg := ps.reg
	ps.mu.Unlock()
	if reg == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(db.Control(context.WithoutCancel(base)), extensionReadinessWait)
		defer cancel()
		_ = reg.RefreshLeaseReadiness(ctx)
	}()
}

// extensionNodeEvent takes what a machine says of a plugin's program: its state, or an event for the plugin's program on
// the hub (node.event: which machine, the event and its params).
func (h *Manager) extensionNodeEvent(m *Machine, event string, params json.RawMessage) {
	if h.extensions == nil {
		return
	}
	switch event {
	case "plugin.node.state":
		var st proto.PluginNodeState
		if json.Unmarshal(params, &st) != nil || st.ID == "" || h.extensions.reg == nil {
			return
		}
		// Reports can update a tracked run, never recreate one after withdrawal.
		pn := &h.extensions.nodes
		pn.mu.Lock()
		defer pn.mu.Unlock()
		if _, tracked := pn.states[st.ID.String()][m.cfg.ID]; tracked {
			h.extensions.keepNodeStateLocked(st.ID.String(), st.Version, m.cfg.ID, st)
		}
	case "plugin.node.event":
		var e proto.PluginNodeEvent
		if json.Unmarshal(params, &e) != nil || e.ID == "" {
			return
		}
		id := e.ID.String()
		// The Messages node only answers reads. It cannot originate events.
		if id == imessageExtensionID || !nodeRevisionActive(h.extensions.reg.SnapshotExact(id), e.Revision) {
			return
		}
		if hp := h.extensions.get(id); hp != nil && hp.proc != nil && hp.proc.Spec().RPC {
			_ = hp.proc.Notify("node.event", map[string]any{"machine_id": m.cfg.ID, "event": e.Event, "params": e.Params})
		}
	}
}

// nodesCall is the plugin protocol's nodes.call from plugin id's program on the hub: a method of its program on one of
// the machines it runs on.
func (h *Manager) nodesCall(ctx context.Context, id string, params json.RawMessage) (any, error) {
	var p struct {
		Machine string          `json:"machine"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Machine == "" || p.Method == "" {
		return nil, &rpc.Error{Code: extension.CodeUnsupported, Message: "nodes.call: machine and method"}
	}
	pl := h.extensions.reg.SnapshotExact(id)
	if id == imessageExtensionID && pl != nil && pl.Record.Source == extension.SourceBuiltin {
		reader := h.imessageProvider.Load()
		if reader == nil || reader.machineID != p.Machine || !reader.revision.Equal(pl.Record.UpdatedAt) || h.imessageMachine(pl) != p.Machine {
			return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "nodes.call: not the selected Mac"}
		}
		if err := h.authorizeIMessageCall(p.Method, p.Params); err != nil {
			return nil, err
		}
		var out json.RawMessage
		err := h.callIMessageMac(ctx, p.Machine, h.imessageEpoch.Load(), p.Method, p.Params, &out)
		return out, err
	}
	if pl == nil || pl.Manifest.NodeProgram() == nil {
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "nodes.call: the plugin has no program on computers"}
	}
	authorize := isOpAuthorizeCall(id, p.Method)
	if authorize && !extensionVersionAtLeast(pl.Record.Version, opAuthorizeMinVersion) {
		return nil, opAuthorizeUpdateRequiredError()
	}
	m := h.machineByID(p.Machine)
	if m == nil || !h.extensions.nodeRunsOn(ctx, pl, m) {
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: fmt.Sprintf("nodes.call: not switched on for machine %s", p.Machine)}
	}
	var generation *string
	if builtinNodeHandoff(id) {
		generation = h.imessageArchive.generation.Load()
		// #16271: only the approved official Messages package may use the imessage node contract, and its calls are
		// scoped to the reader's list and contact-scoped content reads (imessageNodeCallScope).
		if !h.approvedIMessageReader(pl.Record, pl.Manifest) {
			return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "nodes.call: only the official Messages extension may read Messages"}
		}
		if err := h.authorizeIMessageCall(p.Method, p.Params); err != nil {
			return nil, err
		}
	}
	if !m.isOnline() {
		return nil, &rpc.Error{Code: extensionNodeOffline, Message: "machine " + p.Machine + " is offline"}
	}
	var out json.RawMessage
	call := proto.PluginNodeCall{ID: proto.PluginNodeExtensionID(id), Method: p.Method, Params: proto.PluginNodeCallParams(p.Params)}
	if authorize {
		cleaned, err := authorizeNodeParams(p.Params)
		if err != nil {
			return nil, &rpc.Error{Code: extension.CodeUnsupported, Message: "nodes.call: op.authorize params must be a JSON object"}
		}
		call.Params = proto.PluginNodeCallParams(cleaned)
		// The explicit approval probe may wait for the desktop owner. Ordinary nodes.call keeps the caller's deadline.
		cctx, cancel := context.WithTimeout(ctx, opAuthorizeCallBudget)
		defer cancel()
		ctx = cctx
	}
	if authorize || id == imessageExtensionID {
		// A previous release must not answer after a package switch. Older
		// nodes ignore these fields and the host checks again on return.
		call.Version = pl.Record.Version
		call.Revision = extensionNodeRevision(pl)
	}
	if err := m.call(ctx, "plugin.node.call", call, &out); err != nil {
		if authorize && isUnknownNodeMethod(err) {
			return nil, opAuthorizeUpdateRequiredError()
		}
		return nil, err
	}
	if id == imessageExtensionID && (!m.isOnline() || !sameExtensionRevision(h.imessageRow(), pl) || generation != h.imessageArchive.generation.Load() ||
		imessageContentMethod(p.Method) && !h.imessageContentHanded()) {
		return nil, errIMessageArchiveRetired
	}
	if authorize {
		if _, err := parseOpAuthorizeAnswer(out); err != nil {
			if errors.Is(err, errOpAuthorizeStateMissing) {
				return nil, opAuthorizeUpdateRequiredError()
			}
			return nil, &rpc.Error{Code: "invalid_response", Message: "op.authorize returned an unreadable answer; update the 1Password extension and try again"}
		}
	}
	return out, nil
}

// serveNodeExtensionHTTP relays an app's request to plugin id's program on machine mid (its node.http): each request
// opens a stream to the program's socket there (plugin.node.dial), WebSockets included. Only a device with full rights,
// only a machine the plugin is switched on for, as the hub-side program's HTTP (/api/v1/plugins/{id}/…).
func (h *Manager) serveNodeExtensionHTTP(w http.ResponseWriter, r *http.Request) {
	if principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("this device can only read and answer"))
		return
	}
	id, mid := r.PathValue("id"), r.PathValue("mid")
	requestedID := id
	var p *extension.Extension
	if h.extensions != nil {
		p = h.extensions.reg.Get(id)
	}
	m := h.machineByID(mid)
	prefix := "/api/v1/extensions/" + requestedID + "/-/machines/" + mid
	// /transcription/ and /meeting-audio/ are the manager's only, on a computer too.
	if p == nil || p.Manifest.NodeProgram() == nil || !p.Manifest.Node.HTTP || m == nil || transcriptionPath(strings.TrimPrefix(r.URL.Path, prefix)) || meetingAudioPath(strings.TrimPrefix(r.URL.Path, prefix)) ||
		!h.extensions.nodeRunsOn(r.Context(), p, m) {
		writeErrCode(w, http.StatusNotFound, "not_found", fmt.Errorf("plugin %s serves nothing on machine %s", id, mid))
		return
	}
	if !m.isOnline() {
		writeErrCode(w, http.StatusConflict, extensionNodeOffline, i18n.Err("hub-extension_nodes.offline", i18n.Args{"name": m.name()}))
		return
	}
	id = p.Record.ID // Owner aliases route to the exact current node program.
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) { return dialNodeExtension(ctx, m, id) }
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "plugin"
			pr.Out.URL.Path = strings.TrimPrefix(pr.In.URL.Path, prefix)
			if pr.Out.URL.Path == "" {
				pr.Out.URL.Path = "/"
			}
			pr.Out.URL.RawPath = ""
			if raw := strings.TrimPrefix(pr.In.URL.EscapedPath(), prefix); raw != "" && raw != pr.Out.URL.Path {
				pr.Out.URL.RawPath = raw
			}
			// The hub has already checked the caller: the program never sees the app's credential.
			q := pr.Out.URL.Query()
			q.Del("token")
			pr.Out.URL.RawQuery = q.Encode()
			pr.Out.Header.Del("Authorization")
			pr.Out.Host = "plugin"
		},
		// A stream a request (no pooling across them): each is a connection to the program on that machine.
		Transport:     &http.Transport{DialContext: dial, DisableKeepAlives: true},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.Header().Set("Cache-Control", "no-store")
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == "not_running" {
				writeErrCode(w, http.StatusBadGateway, "not_running", fmt.Errorf("plugin %s is not running on %s", id, m.name()))
				return
			}
			writeErr(w, http.StatusBadGateway, fmt.Errorf("plugin %s is not answering on %s: %w", id, m.name(), err))
		},
	}
	w.Header().Del("Cache-Control")
	h.setCallerHeaders(r) // who is calling, as for the extension on the hub's machine (extension_caller.go)
	_ = http.NewResponseController(w).EnableFullDuplex()
	proxy.ServeHTTP(w, r)
}

// dialNodeExtension opens a stream to plugin id's HTTP socket on m: one end of a pipe is the stream, the other the
// connection the proxy talks over.
func dialNodeExtension(ctx context.Context, m *Machine, id string) (net.Conn, error) {
	mux := m.portStreams()
	if mux == nil {
		return nil, fmt.Errorf("%s: %w", m.name(), errOffline)
	}
	if mux.Len() >= maxPortStreams {
		return nil, errors.New("too many connections to this machine")
	}
	sid := streamPrefix + strconv.FormatInt(streamSeq.Add(1), 10)
	if err := mux.Open(sid); err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := m.call(dctx, "plugin.node.dial", map[string]string{"id": sid, "plugin": id}, nil); err != nil {
		mux.Abort(sid, err)
		return nil, err
	}
	stream, conn := net.Pipe()
	mux.Start(sid, stream)
	return conn, nil
}
