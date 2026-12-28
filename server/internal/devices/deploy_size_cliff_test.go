package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

func writeSparseNodeBinaryFor(t *testing.T, dir, goos, arch, version string, targetSize int64) string {
	t.Helper()
	src := updatetest.VersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, version)
	dst := filepath.Join(dir, "personad-"+goos+"-"+arch)
	copyFile(t, src, dst)
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if targetSize > st.Size() {
		if err := os.Truncate(dst, targetSize); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// writeSparseNodeBinary copies a real compiled personad test program and extends
// it to targetSize using a sparse file so the Hub hashes and sends a realistic
// >256 MiB executable size without consuming 256 MiB of disk blocks.
func writeSparseNodeBinary(t *testing.T, dir, version string, targetSize int64) string {
	return writeSparseNodeBinaryFor(t, dir, "linux", "amd64", version, targetSize)
}

type legacySizeCliffNode struct {
	mu               sync.Mutex
	maxSize          int64
	beginCalls       int
	chunkCalls       int
	confirmCalls     int
	lastBegin        proto.NodeUpdateBeginParams
	customSessions   func() (any, error)
	customBegin      func(proto.NodeUpdateBeginParams) (any, error)
	customChunk      func(proto.NodeUpdateChunkParams) (any, error)
	resumeTailBytes  int64
	machine          *Machine
	targetToSwap     string
	nextInstanceID   proto.NodeInstanceID
	swapPeerOnCommit bool
}

func (n *legacySizeCliffNode) handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch method {
	case "sessions.list":
		if n.customSessions != nil {
			return n.customSessions()
		}
		return map[string]any{"sessions": []proto.Session{}}, nil
	case "node.update.begin":
		var p proto.NodeUpdateBeginParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		n.beginCalls++
		n.lastBegin = p
		if n.customBegin != nil {
			return n.customBegin(p)
		}
		if p.Size <= 0 || p.Size > n.maxSize {
			return nil, errors.New(nodeupdate.LegacyInvalidBeginError)
		}
		var offset int64
		if n.resumeTailBytes > 0 && p.Size > n.resumeTailBytes {
			offset = p.Size - n.resumeTailBytes
		}
		return map[string]any{"id": "tx-ok", "offset": offset}, nil
	case "node.update.chunk":
		var p proto.NodeUpdateChunkParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		n.chunkCalls++
		if n.customChunk != nil {
			return n.customChunk(p)
		}
		return map[string]any{"offset": p.Offset + int64(len(p.Data))}, nil
	case "node.update.commit":
		if n.machine != nil && n.targetToSwap != "" {
			instID := n.nextInstanceID
			if instID == "" {
				instID = "inst-upgraded"
			}
			n.machine.mu.Lock()
			n.machine.info.Version = n.targetToSwap
			n.machine.info.Instance = &proto.NodeInstance{
				ID:        instID,
				PID:       9001,
				StartedAt: time.Now().UTC(),
			}
			n.machine.mu.Unlock()
		}
		return map[string]any{"accepted": true, "id": "tx-ok"}, nil
	case "node.update.confirm":
		n.confirmCalls++
		return map[string]any{"ok": true}, nil
	case "node.update.abort":
		return map[string]any{"ok": true}, nil
	}
	return nil, errors.New("unexpected method " + method)
}

func (n *legacySizeCliffNode) calls() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.beginCalls
}

func (n *legacySizeCliffNode) confirms() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.confirmCalls
}

func setupSizeCliffMachine(t *testing.T, cfg MachineConfig, info proto.NodeInfo, maxSize int64) (*Devices, *Machine, *legacySizeCliffNode) {
	t.Helper()
	d := newTestDevices(t)
	d.opts.Store = newMemStore()
	d.cfg.AutoUpdateNodes = true
	m := newMachine(d, cfg)
	m.deployRetry = 5 * time.Millisecond
	m.online = true
	m.info = info
	if cfg.Kind == "ssh" {
		m.via = "ssh"
	} else {
		m.via = cfg.Kind
	}
	d.addEntry(m)
	n := &legacySizeCliffNode{maxSize: maxSize, machine: m}
	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	m.peer = rpc.New("hub", nodeIn)
	nodePeer := rpc.New("node", hubIn)
	m.peer.OnEvent = m.onEvent
	nodePeer.OnRequest = n.handle
	ctx, cancel := context.WithCancel(context.Background())
	d.mu.Lock()
	d.ctx = ctx
	d.mu.Unlock()
	t.Cleanup(func() {
		cancel()
		_ = toNode.Close()
		_ = toHub.Close()
		_ = nodeIn.Close()
		_ = hubIn.Close()
	})
	go m.peer.Serve(ctx, toHub)
	go nodePeer.Serve(ctx, toNode)
	return d, m, n
}

func fakeSSHScript(t *testing.T, exitCode int, stderr string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "ssh.calls")
	done := filepath.Join(dir, "ssh.done")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("printf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\n")
	b.WriteString("cat >/dev/null\n")
	if stderr != "" {
		b.WriteString("printf '%s\\n' " + shellQuote(stderr) + " >&2\n")
	}
	b.WriteString("printf 'done\\n' >> " + shellQuote(done) + "\n")
	b.WriteString(fmt.Sprintf("exit %d\n", exitCode))
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls, done
}

// Reproduces issue #35472: a pre-#35419 Linux personad node with a 256 MiB MaxSize cap
// rejects a >256 MiB package with the opaque legacy Begin error. The Hub must classify the
// bootstrap size cliff, surface an actionable error code and instructions across locales,
// halt auto_update_nodes on subsequent Hub updates/reconnects, allow manual Redeploy, and
// resume automatic RPC upgrades once the node is manually upgraded past the 256 MiB cap.
func TestLegacyNodeBootstrapSizeCliffDetectedAndHaltsAutoRetry(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", binDir)
	t.Setenv("PERSONA_NODE_BUNDLED", "")
	writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

	info := proto.NodeInfo{
		Hostname:     "legacy-linux",
		OS:           "linux",
		Arch:         "amd64",
		Program:      nodeproto.ProgramPersonad,
		Executable:   "/home/user/.persona/bin/personad",
		Version:      "pre-35419-build",
		NodeUpdate:   true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
		Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
	}
	d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "legacy-box", Name: "Legacy Linux", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
	d.cfg.HubVersion = "hub-v1"

	var noticeMu sync.Mutex
	notices := 0
	d.opts.NodeUpdateFailed = func(machine, name, from, target string) {
		noticeMu.Lock()
		notices++
		noticeMu.Unlock()
	}

	m.updateOnConnect(context.Background())
	eventually(t, 15*time.Second, "first automatic deploy attempt finished", func() bool {
		return n.calls() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError != ""
	})

	snap := m.snapshot()
	if !strings.Contains(snap.DeployError, nodeupdate.CodeBootstrapSizeCliff) {
		t.Fatalf("DeployError = %q, want explicit %s code", snap.DeployError, nodeupdate.CodeBootstrapSizeCliff)
	}
	if !strings.Contains(snap.DeployError, "256") {
		t.Fatalf("DeployError = %q, want 256 MiB limit surfaced", snap.DeployError)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		localized := i18n.DeploymentText(lang, snap.DeployError)
		if !strings.Contains(localized, nodeupdate.CodeBootstrapSizeCliff) || !strings.Contains(localized, "256") {
			t.Fatalf("localized (%s) DeployError = %q, want code and 256 MiB guidance", lang, localized)
		}
	}

	var saved nodeDeployRecord
	found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &saved)
	if err != nil || !found || saved.State != "failed" || !saved.BootstrapSizeCliff || saved.BootstrapSizeCliffLimit != nodeupdate.LegacyMaxSize {
		t.Fatalf("saved record = %+v (found=%v err=%v), want failed BootstrapSizeCliff record", saved, found, err)
	}

	// Subsequent Hub upgrade to a newer >256 MiB build must NOT loop auto_update_nodes
	// across updateNodes, updateOnConnect, or queueOfflineNodeUpdate.
	writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+8192)
	d.mu.Lock()
	d.cfg.HubVersion = "hub-v2"
	d.mu.Unlock()

	d.updateNodes(context.Background())
	m.updateOnConnect(context.Background())
	if err := m.queueOfflineNodeUpdate(context.Background()); err != nil {
		t.Fatalf("queueOfflineNodeUpdate: %v", err)
	}
	if got := n.calls(); got != 1 {
		t.Fatalf("node.update.begin called %d times across hub-v1 and hub-v2, want 1", got)
	}
	// Offline queue check must preserve the persisted failed size-cliff record rather than overwriting it with queued.
	var afterQueue nodeDeployRecord
	if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &afterQueue); err != nil || !found || afterQueue.State != "failed" || !afterQueue.BootstrapSizeCliff {
		t.Fatalf("after queueOfflineNodeUpdate record = %+v (found=%v err=%v), want preserved failed cliff record", afterQueue, found, err)
	}
	noticeMu.Lock()
	gotNotices := notices
	noticeMu.Unlock()
	if gotNotices != 1 {
		t.Fatalf("owner failure notices = %d, want 1", gotNotices)
	}

	// Explicit manual Redeploy must still be allowed even when auto_update_nodes is paused.
	run, err := m.startDeployOf(false, false)
	if err != nil {
		t.Fatalf("manual startDeployOf: %v", err)
	}
	if err := m.waitDeploy(context.Background(), run); err == nil || !strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
		t.Fatalf("manual Redeploy err = %v, want %s", err, nodeupdate.CodeBootstrapSizeCliff)
	}
	if got := n.calls(); got != 2 {
		t.Fatalf("manual Redeploy beginCalls = %d, want 2", got)
	}

	// Once the operator upgrades the node once manually onto a post-#35419 build (512 MiB cap),
	// automatic RPC updates immediately resume and succeed.
	n.mu.Lock()
	n.maxSize = nodeupdate.MaxSize
	n.resumeTailBytes = 4096
	n.targetToSwap = "hub-v2"
	n.nextInstanceID = "inst-new-512m"
	n.mu.Unlock()

	m.mu.Lock()
	m.info.Version = "mid-512m-build"
	m.info.Instance = &proto.NodeInstance{ID: "inst-mid-512m", PID: 2002, StartedAt: time.Now().UTC()}
	m.mu.Unlock()

	m.updateOnConnect(context.Background())
	eventually(t, 15*time.Second, "automatic RPC upgrade succeeds after manual bootstrap", func() bool {
		return n.confirms() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError == ""
	})
	var upgraded nodeDeployRecord
	if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &upgraded); err != nil || !found || upgraded.State != "succeeded" || upgraded.BootstrapSizeCliff {
		t.Fatalf("upgraded record = %+v (found=%v err=%v), want succeeded with BootstrapSizeCliff=false", upgraded, found, err)
	}
}

func TestBootstrapSizeCliffDetailedNodeErrorDetected(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", binDir)
	t.Setenv("PERSONA_NODE_BUNDLED", "")
	writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

	info := proto.NodeInfo{
		Hostname:     "capped-linux",
		OS:           "linux",
		Arch:         "amd64",
		Program:      nodeproto.ProgramPersonad,
		Version:      "capped-256m-build",
		NodeUpdate:   true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate},
	}
	d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "capped-box", Name: "Capped Linux", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
	d.cfg.HubVersion = "hub-v1"
	n.customBegin = func(p proto.NodeUpdateBeginParams) (any, error) {
		return nil, fmt.Errorf("invalid node executable size: %d bytes (%.2f MiB) exceeds the maximum %d bytes (256 MiB)",
			p.Size, float64(p.Size)/(1<<20), nodeupdate.LegacyMaxSize)
	}

	m.updateOnConnect(context.Background())
	eventually(t, 15*time.Second, "detailed size cliff failure recorded", func() bool {
		return n.calls() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError != ""
	})
	if got := m.snapshot().DeployError; !strings.Contains(got, nodeupdate.CodeBootstrapSizeCliff) {
		t.Fatalf("DeployError = %q, want %s", got, nodeupdate.CodeBootstrapSizeCliff)
	}
	d.updateNodes(context.Background())
	if got := n.calls(); got != 1 {
		t.Fatalf("beginCalls = %d after updateNodes, want 1", got)
	}
}

// A configured SSH resident Linux personad machine that hits the 256 MiB RPC size cliff
// automatically falls back to its configured SSH deploy channel and unblocks cleanly.
func TestBootstrapSizeCliffSSHConfiguredMachineFallsBack(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", binDir)
	t.Setenv("PERSONA_NODE_BUNDLED", "")
	// Build the test binary before prepending fake ssh onto PATH.
	writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

	callsFile, doneFile := fakeSSHScript(t, 0, "")
	origPoll, origWait := deployPoll, deployWait
	deployPoll, deployWait = 10*time.Millisecond, 5*time.Second
	t.Cleanup(func() { deployPoll, deployWait = origPoll, origWait })

	info := proto.NodeInfo{
		Hostname:     "ssh-linux",
		OS:           "linux",
		Arch:         "amd64",
		Program:      nodeproto.ProgramPersonad,
		Executable:   "/opt/persona/bin/personad",
		Version:      "pre-35419-build",
		NodeUpdate:   true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
		Instance:     &proto.NodeInstance{ID: "inst-ssh-old", PID: 3001, StartedAt: time.Now().UTC()},
	}
	cfg := MachineConfig{ID: "ssh-box", Name: "SSH Linux", Kind: "ssh", SSHHost: "ssh-box.example.invalid"}
	d, m, n := setupSizeCliffMachine(t, cfg, info, nodeupdate.LegacyMaxSize)
	d.cfg.HubVersion = "hub-v1"

	// Simulate the resident coming back on the new build right after sshInstall finishes.
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	t.Cleanup(func() {
		cancelWatch()
		watchWG.Wait()
	})
	go func() {
		defer watchWG.Done()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(doneFile); err != nil {
					continue
				}
				_, newIn := io.Pipe()
				newPeer := rpc.New("hub-new", newIn)
				m.mu.Lock()
				m.peer = newPeer
				m.online = true
				m.connectedAt = time.Now()
				m.info.Version = "hub-v1"
				m.info.Instance = &proto.NodeInstance{ID: "inst-ssh-new", PID: 3002, StartedAt: time.Now().UTC()}
				m.mu.Unlock()
				<-watchCtx.Done()
				_ = newIn.Close()
				return
			}
		}
	}()

	m.updateOnConnect(context.Background())
	eventually(t, 15*time.Second, "SSH bootstrap fallback succeeded", func() bool {
		return !m.snapshot().Deploying && m.snapshot().NodeVersion == "hub-v1"
	})

	if snap := m.snapshot(); snap.DeployError != "" {
		t.Fatalf("DeployError after SSH bootstrap fallback = %q, want empty", snap.DeployError)
	}
	if got := n.calls(); got != 1 {
		t.Fatalf("node.update.begin calls = %d, want 1", got)
	}
	gotSSH := strings.Join(sshCalls(t, callsFile), "\n")
	if !strings.Contains(gotSSH, "ssh-box.example.invalid") || !strings.Contains(gotSSH, "/opt/persona/bin/personad") {
		t.Fatalf("ssh calls = %q, want host ssh-box.example.invalid and target /opt/persona/bin/personad", gotSSH)
	}
	var saved nodeDeployRecord
	if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &saved); err != nil || !found || saved.State != "succeeded" || saved.BootstrapSizeCliff {
		t.Fatalf("saved record = %+v (found=%v err=%v), want succeeded with BootstrapSizeCliff=false", saved, found, err)
	}
}

func TestBootstrapSizeCliffSSHFallbackFailureSurfacesGuidanceAndHaltsAutoRetry(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", binDir)
	t.Setenv("PERSONA_NODE_BUNDLED", "")
	writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

	callsFile, _ := fakeSSHScript(t, deployExitWrapper, "/opt/persona/wrapper is a script")

	info := proto.NodeInfo{
		Hostname:     "ssh-wrapper-linux",
		OS:           "linux",
		Arch:         "amd64",
		Program:      nodeproto.ProgramPersonad,
		Executable:   "/opt/persona/bin/personad",
		Version:      "pre-35419-build",
		NodeUpdate:   true,
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate},
	}
	cfg := MachineConfig{ID: "ssh-wrap", Name: "SSH Wrapper", Kind: "ssh", SSHHost: "wrap.example.invalid", RemoteBin: "/opt/persona/wrapper"}
	d, m, n := setupSizeCliffMachine(t, cfg, info, nodeupdate.LegacyMaxSize)
	d.cfg.HubVersion = "hub-v1"

	m.updateOnConnect(context.Background())
	eventually(t, 15*time.Second, "SSH fallback wrapper refusal recorded", func() bool {
		return n.calls() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError != ""
	})

	snap := m.snapshot()
	if !strings.Contains(snap.DeployError, nodeupdate.CodeBootstrapSizeCliff) {
		t.Fatalf("DeployError = %q, want %s", snap.DeployError, nodeupdate.CodeBootstrapSizeCliff)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		localized := i18n.DeploymentText(lang, snap.DeployError)
		if !strings.Contains(localized, nodeupdate.CodeBootstrapSizeCliff) || !strings.Contains(localized, "/opt/persona/wrapper") {
			t.Fatalf("localized (%s) DeployError = %q, want code and wrapper path", lang, localized)
		}
	}
	if gotSSH := strings.Join(sshCalls(t, callsFile), "\n"); !strings.Contains(gotSSH, "/opt/persona/wrapper") {
		t.Fatalf("ssh calls = %q, want explicit RemoteBin /opt/persona/wrapper respected", gotSSH)
	}

	// Next Hub version must not keep retrying the failed cliff automatically.
	writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+8192)
	d.mu.Lock()
	d.cfg.HubVersion = "hub-v2"
	d.mu.Unlock()
	d.updateNodes(context.Background())
	m.updateOnConnect(context.Background())
	if got := n.calls(); got != 1 {
		t.Fatalf("beginCalls = %d after hub-v2, want 1", got)
	}
}

func TestOrdinaryBeginErrorsNotMisclassifiedAsSizeCliff(t *testing.T) {
	t.Run("small-binary-legacy-begin-error", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		// Normal small binary (<= 256 MiB).
		writeSparseNodeBinary(t, binDir, "hub-v1", 0)

		callsFile, _ := fakeSSHScript(t, 255, "should not be called")
		info := proto.NodeInfo{
			Hostname:     "ssh-small",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "old-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "ssh-small", Kind: "ssh", SSHHost: "small.example.invalid"}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"
		n.customBegin = func(proto.NodeUpdateBeginParams) (any, error) {
			return nil, errors.New(nodeupdate.LegacyInvalidBeginError)
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		err = m.waitDeploy(context.Background(), run)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("small binary misclassified as size cliff: %v", err)
		}
		if len(sshCalls(t, callsFile)) != 0 {
			t.Fatalf("unexpected SSH fallback on <=256 MiB begin error")
		}
	})

	t.Run("large-binary-post-35495-hash-or-version-error", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		callsFile, _ := fakeSSHScript(t, 255, "should not be called")
		info := proto.NodeInfo{
			Hostname:     "ssh-hash-err",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "new-512m-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "ssh-hash", Kind: "ssh", SSHHost: "hash.example.invalid"}, info, nodeupdate.MaxSize)
		d.cfg.HubVersion = "hub-v1"
		n.customBegin = func(proto.NodeUpdateBeginParams) (any, error) {
			return nil, errors.New("invalid node executable sha256 or version")
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		err = m.waitDeploy(context.Background(), run)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("hash/version error misclassified as size cliff: %v", err)
		}
		if len(sshCalls(t, callsFile)) != 0 {
			t.Fatalf("unexpected SSH fallback on sha256/version error")
		}
	})

	t.Run("over-512m-error-from-new-node-not-256m-cliff", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "link-512m-err",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "new-512m-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "link-512m", Kind: kindLink}, info, nodeupdate.MaxSize)
		d.cfg.HubVersion = "hub-v1"
		n.customBegin = func(p proto.NodeUpdateBeginParams) (any, error) {
			return nil, fmt.Errorf("invalid node executable size: %d bytes (520.00 MiB) exceeds the maximum %d bytes (512 MiB)",
				nodeupdate.MaxSize+(8<<20), nodeupdate.MaxSize)
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		err = m.waitDeploy(context.Background(), run)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("512 MiB node rejection misclassified as 256 MiB bootstrap cliff: %v", err)
		}
	})
}

func TestNormalUpgradesWithinNodeCapSucceedOverRPC(t *testing.T) {
	t.Run("under-256m-to-legacy-node", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-small", 0)

		info := proto.NodeInfo{
			Hostname:     "legacy-small",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-small-old", PID: 4001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "small-ok", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-small"
		n.resumeTailBytes = 4096
		n.targetToSwap = "hub-small"
		n.nextInstanceID = "inst-small-new"

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err != nil {
			t.Fatalf("waitDeploy(<=256 MiB): %v", err)
		}
		if n.confirms() != 1 {
			t.Fatalf("confirms = %d, want 1", n.confirms())
		}
	})

	t.Run("over-256m-to-512m-node", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-big", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "new-512m",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "post-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-big-old", PID: 5001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "big-ok", Kind: kindLink}, info, nodeupdate.MaxSize)
		d.cfg.HubVersion = "hub-big"
		n.resumeTailBytes = 4096
		n.targetToSwap = "hub-big"
		n.nextInstanceID = "inst-big-new"

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err != nil {
			t.Fatalf("waitDeploy(>256 MiB to 512 MiB node): %v", err)
		}
		if n.confirms() != 1 {
			t.Fatalf("confirms = %d, want 1", n.confirms())
		}
	})
}

func TestBootstrapSizeCliffAutoUpdateGateProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		state := rapid.SampledFrom([]string{"", "queued", "succeeded", "failed"}).Draw(t, "state")
		cliffFlag := rapid.Bool().Draw(t, "cliffFlag")
		limit := rapid.SampledFrom([]int64{0, nodeupdate.LegacyMaxSize, 128 << 20}).Draw(t, "limit")
		fromVer := rapid.SampledFrom([]string{"", "v-old", "v-mid"}).Draw(t, "fromVer")
		curVer := rapid.SampledFrom([]string{"", "v-old", "v-mid", "v-new"}).Draw(t, "curVer")
		prevInst := proto.NodeInstanceID(rapid.SampledFrom([]string{"", "inst-1", "inst-2"}).Draw(t, "prevInst"))
		curInstID := proto.NodeInstanceID(rapid.SampledFrom([]string{"", "inst-1", "inst-2"}).Draw(t, "curInst"))
		hasGzip := rapid.Bool().Draw(t, "hasGzip")
		protocol := rapid.SampledFrom([]int{0, nodeproto.Version}).Draw(t, "protocol")
		pkgSize := rapid.SampledFrom([]int64{0, 80 << 20, 128 << 20, nodeupdate.LegacyMaxSize, nodeupdate.LegacyMaxSize + 1, 300 << 20}).Draw(t, "pkgSize")

		explicitNode := rapid.Bool().Draw(t, "explicitNode")
		attemptFrom := rapid.SampledFrom([]string{"", "attempt-v1", "v-other"}).Draw(t, "attemptFrom")
		attemptInst := proto.NodeInstanceID(rapid.SampledFrom([]string{"", "attempt-inst-1", "inst-other"}).Draw(t, "attemptInst"))

		caps := []string{nodeproto.Sessions, nodeproto.NodeUpdate}
		if hasGzip {
			caps = append(caps, nodeproto.NodeUpdateGzip)
		}
		var curInst *proto.NodeInstance
		if curInstID != "" {
			curInst = &proto.NodeInstance{ID: curInstID, PID: 123, StartedAt: time.Unix(1700000000, 0).UTC()}
		}
		info := proto.NodeInfo{
			Protocol:     protocol,
			Version:      curVer,
			Capabilities: caps,
			Instance:     curInst,
		}
		rec := nodeDeployRecord{
			State:                   state,
			From:                    fromVer,
			PreviousInstance:        prevInst,
			BootstrapSizeCliff:      cliffFlag,
			BootstrapSizeCliffLimit: limit,
		}
		if explicitNode {
			rec.From = attemptFrom
			rec.PreviousInstance = attemptInst
			rec.BootstrapSizeCliffNode = &bootstrapSizeCliffNode{
				Version:  fromVer,
				Instance: prevInst,
			}
		}

		blocked := isBlockedByBootstrapSizeCliff(info, rec, pkgSize)
		effLimit := effectiveSizeCliffLimit(limit)

		if state != "failed" || !cliffFlag {
			if blocked {
				t.Fatalf("blocked=true when state=%q cliffFlag=%v", state, cliffFlag)
			}
			return
		}
		if protocol > 0 && hasGzip {
			if blocked {
				t.Fatalf("blocked=true for post-#38728 node announcing gzip capability")
			}
			return
		}
		if pkgSize > 0 && pkgSize <= effLimit {
			if blocked {
				t.Fatalf("blocked=true when pkgSize=%d <= limit=%d", pkgSize, effLimit)
			}
			return
		}
		if fromVer != "" && curVer != "" {
			want := fromVer == curVer
			if blocked != want {
				t.Fatalf("from=%q cur=%q -> blocked=%v, want %v", fromVer, curVer, blocked, want)
			}
			return
		}
		if prevInst != "" && curInstID != "" {
			want := prevInst == curInstID
			if blocked != want {
				t.Fatalf("prevInst=%q curInst=%q -> blocked=%v, want %v", prevInst, curInstID, blocked, want)
			}
			return
		}
		// Without an overlapping comparable version or instance dimension (including an offline
		// node, a partial reconnect, or a cliff recorded with both Version and Instance empty),
		// we lack proof that the node moved off the stranded build and must remain paused.
		if !blocked {
			t.Fatalf("unresolved identity (from=%q cur=%q prevInst=%q curInst=%q) -> blocked=false, want true",
				fromVer, curVer, prevInst, curInstID)
		}
	})
}

// A manual Redeploy that fails before node.update.begin (such as a release download failure
// or an idle-check / connection error) must keep the previously recorded size-cliff pause so
// later Hub upgrades do not resume automatic oversized RPC loops. Once the node proves it
// accepts >256 MiB at node.update.begin or upgrades past the cliff (or the package shrinks
// within the cap), the cliff clears normally.
func TestManualRedeployPreBeginFailurePreservesSizeCliff(t *testing.T) {
	t.Run("download-failure-and-idle-failure-preserve-cliff", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Executable:   "/home/user/.persona/bin/personad",
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "legacy-manual", Name: "Legacy Manual", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"

		// Step 1: initial automatic update hits the 256 MiB cliff.
		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "initial size cliff recorded", func() bool {
			return n.calls() == 1 && !m.snapshot().Deploying && strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		})

		// Step 2: manual Redeploy fails during package download (pre-Begin).
		// Remove local binary and publish a release manifest whose .gz archive is missing so
		// startDeployOf resolves the target and runRPCDeploymentWith fails inside fetchDeployment.
		smallBin := updatetest.VersionedProgram(t, nodeproto.ProgramPersonad, "linux", "amd64", "hub-v2")
		site := newFakeRelease(t)
		site.publish(t, "hub-v2", overlapping("hub-v2", 2), false, map[string]string{
			"personad-linux-amd64": smallBin,
		})
		site.mu.Lock()
		delete(site.files, "/hub-v2/personad-linux-amd64.gz")
		site.mu.Unlock()
		if err := os.Remove(filepath.Join(binDir, "personad-linux-amd64")); err != nil {
			t.Fatal(err)
		}

		d.mu.Lock()
		d.cfg.HubVersion = "hub-v2"
		d.cfg.NodePackagesURL = site.srv.URL
		d.mu.Unlock()

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("manual startDeployOf (download failure): %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err == nil {
			t.Fatal("expected manual Redeploy download failure, got nil")
		}
		if got := n.calls(); got != 1 {
			t.Fatalf("beginCalls after pre-Begin download failure = %d, want 1", got)
		}

		// Saved record and in-memory state must preserve the size-cliff pause.
		var afterDownload nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &afterDownload); err != nil || !found ||
			afterDownload.State != "failed" || !afterDownload.BootstrapSizeCliff || afterDownload.BootstrapSizeCliffLimit != nodeupdate.LegacyMaxSize {
			t.Fatalf("after pre-Begin download failure record = %+v (found=%v err=%v), want preserved BootstrapSizeCliff", afterDownload, found, err)
		}

		// Step 3: Hub upgrades to hub-v3 (>256 MiB local build); automatic updates must stay paused.
		writeSparseNodeBinary(t, binDir, "hub-v3", nodeupdate.LegacyMaxSize+8192)
		d.mu.Lock()
		d.cfg.HubVersion = "hub-v3"
		d.cfg.NodePackagesURL = ""
		d.mu.Unlock()

		d.updateNodes(context.Background())
		m.updateOnConnect(context.Background())
		if got := n.calls(); got != 1 {
			t.Fatalf("beginCalls after hub-v3 auto-update checks = %d, want 1", got)
		}

		// Step 4: manual Redeploy fails during pre-Begin idle check (sessions.list error).
		n.mu.Lock()
		n.customSessions = func() (any, error) {
			return nil, errors.New("temporary rpc disconnect")
		}
		n.mu.Unlock()

		run2, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("manual startDeployOf (sessions.list failure): %v", err)
		}
		if err := m.waitDeploy(context.Background(), run2); err == nil {
			t.Fatal("expected manual Redeploy sessions.list failure, got nil")
		}
		if got := n.calls(); got != 1 {
			t.Fatalf("beginCalls after pre-Begin sessions.list failure = %d, want 1", got)
		}

		// Hub upgrades to hub-v4 (>256 MiB); automatic updates must STILL stay paused.
		n.mu.Lock()
		n.customSessions = nil
		n.mu.Unlock()
		writeSparseNodeBinary(t, binDir, "hub-v4", nodeupdate.LegacyMaxSize+12288)
		d.mu.Lock()
		d.cfg.HubVersion = "hub-v4"
		d.mu.Unlock()

		d.updateNodes(context.Background())
		m.updateOnConnect(context.Background())
		if got := n.calls(); got != 1 {
			t.Fatalf("beginCalls after hub-v4 auto-update checks = %d, want 1", got)
		}

		// Step 5: Once a package fits within the 256 MiB cap, automatic update resumes and clears the cliff.
		writeSparseNodeBinary(t, binDir, "hub-small", 0)
		d.mu.Lock()
		d.cfg.HubVersion = "hub-small"
		d.mu.Unlock()

		n.mu.Lock()
		n.resumeTailBytes = 4096
		n.targetToSwap = "hub-small"
		n.nextInstanceID = "inst-small-ok"
		n.mu.Unlock()

		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "smaller <=256 MiB package auto-upgrade succeeds", func() bool {
			return n.confirms() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError == ""
		})
		var cleared nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &cleared); err != nil || !found || cleared.State != "succeeded" || cleared.BootstrapSizeCliff {
			t.Fatalf("cleared record = %+v (found=%v err=%v), want succeeded with BootstrapSizeCliff=false", cleared, found, err)
		}
	})

	t.Run("begin-accepting-oversized-package-clears-cliff-even-if-chunk-fails", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "same-version-string",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "legacy-begin-clear", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"

		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "initial cliff recorded", func() bool {
			return n.calls() == 1 && !m.snapshot().Deploying && strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		})

		// Node now accepts >256 MiB in Begin (for example replaced in place), but fails during chunk transfer.
		n.mu.Lock()
		n.maxSize = nodeupdate.MaxSize
		n.resumeTailBytes = 4096
		n.customChunk = func(proto.NodeUpdateChunkParams) (any, error) {
			return nil, errors.New("transient chunk io error")
		}
		n.mu.Unlock()

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("manual startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err == nil {
			t.Fatal("expected chunk failure, got nil")
		}

		var rec nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &rec); err != nil || !found || rec.BootstrapSizeCliff {
			t.Fatalf("after Begin accepted >256 MiB record = %+v (found=%v err=%v), want BootstrapSizeCliff=false", rec, found, err)
		}
		m.mu.Lock()
		stillActive := m.deploySizeCliff.active
		m.mu.Unlock()
		if stillActive {
			t.Fatal("in-memory deploySizeCliff.active = true after Begin accepted >256 MiB, want false")
		}
	})
}

// After a manager restart, an offline machine can have empty Version and nil Instance while
// its saved deploy record holds a failed BootstrapSizeCliff with non-empty From and
// PreviousInstance. queueOfflineNodeUpdate must preserve the failed cliff record instead of
// replacing it with a queued update, and nodeUpdateConnected must recheck the size cliff
// before starting any queued update on reconnect.
func TestOfflineRestartPreservesCliffAndRechecksQueuedResume(t *testing.T) {
	t.Run("offline-machine-empty-identity-preserves-failed-cliff-record", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+4096)

		store := newMemStore()
		cliffRecord := nodeDeployRecord{
			Target:                  "hub-v1",
			State:                   "failed",
			Error:                   i18n.Err("devices-deploy.bootstrap_size_cliff", i18n.Args{"limit": "256", "size": "256.00"}).Error(),
			At:                      time.Now().UTC(),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if err := store.PutSetting(context.Background(), "node.deploy.restarted-link", cliffRecord); err != nil {
			t.Fatal(err)
		}

		// Simulate a freshly restarted manager where the offline Link machine has OS/Arch
		// metadata but empty Version and nil Instance, and no in-memory deploySizeCliff yet.
		d := newTestDevices(t)
		d.opts.Store = store
		d.cfg.AutoUpdateNodes = true
		d.cfg.HubVersion = "hub-v2"
		m := newMachine(d, MachineConfig{ID: "restarted-link", Name: "Restarted Link", Kind: kindLink})
		m.online = false
		m.via = kindLink
		m.info = proto.NodeInfo{
			OS:      "linux",
			Arch:    "amd64",
			Program: nodeproto.ProgramPersonad,
		}
		d.addEntry(m)

		d.updateNodes(context.Background())
		if err := m.queueOfflineNodeUpdate(context.Background()); err != nil {
			t.Fatalf("queueOfflineNodeUpdate: %v", err)
		}

		var saved nodeDeployRecord
		if found, err := store.Setting(context.Background(), m.deployRecordKey(), &saved); err != nil || !found {
			t.Fatalf("load record: found=%v err=%v", found, err)
		}
		if saved.State != "failed" || !saved.BootstrapSizeCliff || saved.Target != "hub-v1" {
			t.Fatalf("after offline updateNodes/queueOfflineNodeUpdate record = %+v, want preserved failed cliff record", saved)
		}

		// When the stranded node reconnects, neither nodeUpdateConnected nor updateOnConnect
		// may start an oversized RPC deploy.
		n := &legacySizeCliffNode{maxSize: nodeupdate.LegacyMaxSize, machine: m}
		toNode, nodeIn := io.Pipe()
		toHub, hubIn := io.Pipe()
		m.peer = rpc.New("hub", nodeIn)
		nodePeer := rpc.New("node", hubIn)
		m.peer.OnEvent = m.onEvent
		nodePeer.OnRequest = n.handle
		ctx, cancel := context.WithCancel(context.Background())
		d.mu.Lock()
		d.ctx = ctx
		d.mu.Unlock()
		t.Cleanup(func() {
			cancel()
			_ = toNode.Close()
			_ = toHub.Close()
			_ = nodeIn.Close()
			_ = hubIn.Close()
		})
		go m.peer.Serve(ctx, toHub)
		go nodePeer.Serve(ctx, toNode)

		connectedInfo := proto.NodeInfo{
			Hostname:     "restarted-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		m.mu.Lock()
		m.online = true
		m.info = connectedInfo
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, m.peer, connectedInfo)
		m.updateOnConnect(ctx)
		if got := n.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times on stranded reconnect, want 0", got)
		}
		if !strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("DeployError after reconnect = %q, want %s", m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		}
	})

	t.Run("queued-record-rechecks-size-cliff-before-resuming-on-connect", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "queued-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "queued-cliff", Name: "Queued Cliff", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v2"

		// Seed a queued record that carries prior bootstrap size-cliff knowledge (for example
		// after an interrupted manual Redeploy or persisted queue across a restart).
		queued := nodeDeployRecord{
			Target:                  "hub-v2",
			State:                   "queued",
			Phase:                   "waiting_idle",
			At:                      time.Now().UTC(),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}

		m.nodeUpdateConnected(context.Background(), m.peer, info)
		eventually(t, 15*time.Second, "queued cliff record paused without calling node.update.begin", func() bool {
			var rec nodeDeployRecord
			found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &rec)
			return err == nil && found && rec.State == "failed" && rec.BootstrapSizeCliff
		})
		if got := n.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times on queued cliff resume, want 0", got)
		}
		if !strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("DeployError = %q, want %s", m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		}

		// Once the node upgrades past the 256 MiB cap, a queued record resumes and completes.
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		n.maxSize = nodeupdate.MaxSize
		n.resumeTailBytes = 4096
		n.targetToSwap = "hub-v2"
		n.nextInstanceID = "inst-upgraded-2"
		n.mu.Unlock()
		upgradedInfo := info
		upgradedInfo.Version = "mid-512m-build"
		upgradedInfo.Instance = &proto.NodeInstance{ID: "inst-mid-2", PID: 2002, StartedAt: time.Now().UTC()}
		m.mu.Lock()
		m.info = upgradedInfo
		m.mu.Unlock()

		m.nodeUpdateConnected(context.Background(), m.peer, upgradedInfo)
		eventually(t, 15*time.Second, "queued record resumes after node upgrades past cliff", func() bool {
			return n.confirms() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError == ""
		})
	})
}

func TestPauseQueuedSizeCliffSkipsConcurrentDeployAndNotifiesOwner(t *testing.T) {
	t.Run("yields-when-concurrent-deploy-starts-during-lookup", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "race-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "race-cliff", Name: "Race Cliff", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v2"

		var noticeMu sync.Mutex
		notices := 0
		d.opts.NodeUpdateFailed = func(machine, name, from, target string) {
			noticeMu.Lock()
			notices++
			noticeMu.Unlock()
		}

		// Simulate an active manual Redeploy already transferring with a live transaction while
		// a stale queued-pause path tries to pause an older queued record.
		activeRec := nodeDeployRecord{
			Target:        "hub-v2",
			State:         "queued",
			Phase:         "transferring",
			TransactionID: "tx-active-manual",
			At:            time.Now().UTC(),
			Auto:          false,
			From:          "pre-35419-build",
		}
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), activeRec); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.deploying = true
		m.deployPhase = "transferring"
		m.deployErr = ""
		m.mu.Unlock()

		staleQueued := nodeDeployRecord{
			Target:                  "hub-v2",
			State:                   "queued",
			Phase:                   "waiting_idle",
			At:                      activeRec.At.Add(-time.Minute),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if paused := m.pauseQueuedSizeCliffRecord(context.Background(), m.peer, info, staleQueued, nodeupdate.LegacyMaxSize, nodeupdate.LegacyMaxSize+4096); paused {
			t.Fatal("pauseQueuedSizeCliffRecord returned true while m.deploying=true, want false")
		}

		var gotRec nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &gotRec); err != nil || !found {
			t.Fatalf("load record: found=%v err=%v", found, err)
		}
		if gotRec.State != "queued" || gotRec.Phase != "transferring" || gotRec.TransactionID != "tx-active-manual" {
			t.Fatalf("active deploy record clobbered by queued pause: got %+v", gotRec)
		}
		if snap := m.snapshot(); !snap.Deploying || snap.DeployError != "" {
			t.Fatalf("machine card corrupted mid-deploy: deploying=%v err=%q", snap.Deploying, snap.DeployError)
		}
		if n.calls() != 0 {
			t.Fatalf("unexpected begin calls: %d", n.calls())
		}
		noticeMu.Lock()
		gotNotices := notices
		noticeMu.Unlock()
		if gotNotices != 0 {
			t.Fatalf("notices = %d while yielding to active deploy, want 0", gotNotices)
		}
	})

	t.Run("yields-when-persisted-record-changed-before-pause", func(t *testing.T) {
		info := proto.NodeInfo{
			Hostname:     "stale-rec-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, _ := setupSizeCliffMachine(t, MachineConfig{ID: "stale-rec-cliff", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		newer := nodeDeployRecord{
			Target: "hub-v2",
			State:  "succeeded",
			At:     time.Now().UTC(),
		}
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), newer); err != nil {
			t.Fatal(err)
		}
		staleQueued := nodeDeployRecord{
			Target:                  "hub-v2",
			State:                   "queued",
			Phase:                   "waiting_idle",
			At:                      newer.At.Add(-time.Minute),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if paused := m.pauseQueuedSizeCliffRecord(context.Background(), m.peer, info, staleQueued, nodeupdate.LegacyMaxSize, nodeupdate.LegacyMaxSize+4096); paused {
			t.Fatal("pauseQueuedSizeCliffRecord returned true when persisted record already succeeded, want false")
		}
		var gotRec nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &gotRec); err != nil || !found || gotRec.State != "succeeded" {
			t.Fatalf("persisted succeeded record = %+v (found=%v err=%v), want untouched succeeded", gotRec, found, err)
		}
	})

	t.Run("notifies-owner-once-when-auto-queued-record-pauses-to-failed", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "notify-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "notify-cliff", Name: "Notify Cliff", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v2"

		var noticeMu sync.Mutex
		var noticedTargets []string
		d.opts.NodeUpdateFailed = func(machine, name, from, target string) {
			noticeMu.Lock()
			noticedTargets = append(noticedTargets, target)
			noticeMu.Unlock()
		}

		queued := nodeDeployRecord{
			Target:                  "hub-v2",
			State:                   "queued",
			Phase:                   "waiting_idle",
			At:                      time.Now().UTC(),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}

		m.nodeUpdateConnected(context.Background(), m.peer, info)
		eventually(t, 15*time.Second, "auto queued record paused to failed", func() bool {
			var rec nodeDeployRecord
			found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &rec)
			return err == nil && found && rec.State == "failed" && rec.BootstrapSizeCliff
		})
		if got := n.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times, want 0", got)
		}
		noticeMu.Lock()
		gotFirst := append([]string(nil), noticedTargets...)
		noticeMu.Unlock()
		if len(gotFirst) != 1 || gotFirst[0] != "hub-v2" {
			t.Fatalf("owner failure notices = %v, want [hub-v2]", gotFirst)
		}

		// A repeated pause for the same target must stay deduplicated by node.deploy_notice.<id>.
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}
		m.nodeUpdateConnected(context.Background(), m.peer, info)
		eventually(t, 15*time.Second, "repeated queued record paused again", func() bool {
			var rec nodeDeployRecord
			found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &rec)
			return err == nil && found && rec.State == "failed" && rec.BootstrapSizeCliff
		})
		noticeMu.Lock()
		gotSecond := append([]string(nil), noticedTargets...)
		noticeMu.Unlock()
		if len(gotSecond) != 1 {
			t.Fatalf("owner failure notices after repeat = %v, want deduplicated count 1", gotSecond)
		}
	})
}

func TestUncachedRemoteBuildSizeNotInventedOnSizeCliff(t *testing.T) {
	t.Run("small-uncached-remote-build-succeeds-without-false-cliff", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")

		smallBin := updatetest.VersionedProgram(t, nodeproto.ProgramPersonad, otherOS, otherArch, "hub-small-remote")
		site := newFakeRelease(t)
		site.publish(t, "hub-small-remote", overlapping("hub-small-remote", 2), false, map[string]string{
			"personad-" + otherOS + "-" + otherArch: smallBin,
		})

		info := proto.NodeInfo{
			Hostname:     "remote-small-linux",
			OS:           otherOS,
			Arch:         otherArch,
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "remote-small", Name: "Remote Small", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-small-remote"
		d.cfg.NodePackagesURL = site.srv.URL
		n.resumeTailBytes = 4096
		n.targetToSwap = "hub-small-remote"
		n.nextInstanceID = "inst-small-remote-ok"

		queued := nodeDeployRecord{
			Target:                  "hub-small-remote",
			State:                   "queued",
			Phase:                   "waiting_idle",
			At:                      time.Now().UTC(),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}

		m.nodeUpdateConnected(context.Background(), m.peer, info)
		eventually(t, 15*time.Second, "small uncached remote build downloaded and confirmed over RPC", func() bool {
			return n.confirms() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError == ""
		})
		var saved nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &saved); err != nil || !found || saved.State != "succeeded" || saved.BootstrapSizeCliff {
			t.Fatalf("saved record = %+v (found=%v err=%v), want succeeded with BootstrapSizeCliff=false", saved, found, err)
		}
	})

	t.Run("oversized-uncached-remote-build-reports-real-size-without-begin", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")

		// Build a 258 MiB binary (sparse zeros compress tiny in gzip, so publish is fast).
		const realOversized = nodeupdate.LegacyMaxSize + (2 << 20)
		stageDir := t.TempDir()
		bigBin := writeSparseNodeBinaryFor(t, stageDir, otherOS, otherArch, "hub-big-remote", realOversized)
		site := newFakeRelease(t)
		site.publish(t, "hub-big-remote", overlapping("hub-big-remote", 3), false, map[string]string{
			"personad-" + otherOS + "-" + otherArch: bigBin,
		})

		info := proto.NodeInfo{
			Hostname:     "remote-big-linux",
			OS:           otherOS,
			Arch:         otherArch,
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "remote-big", Name: "Remote Big", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-big-remote"
		d.cfg.NodePackagesURL = site.srv.URL

		var noticeMu sync.Mutex
		notices := 0
		d.opts.NodeUpdateFailed = func(machine, name, from, target string) {
			noticeMu.Lock()
			notices++
			noticeMu.Unlock()
		}

		queued := nodeDeployRecord{
			Target:                  "hub-big-remote",
			State:                   "queued",
			Phase:                   "waiting_idle",
			At:                      time.Now().UTC(),
			Auto:                    true,
			From:                    "pre-35419-build",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}

		m.nodeUpdateConnected(context.Background(), m.peer, info)
		eventually(t, 30*time.Second, "oversized uncached remote build fetched and failed with real size", func() bool {
			var rec nodeDeployRecord
			found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &rec)
			return err == nil && found && rec.State == "failed" && rec.BootstrapSizeCliff && !m.snapshot().Deploying
		})
		if got := n.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times on oversized remote build, want 0", got)
		}
		snap := m.snapshot()
		if !strings.Contains(snap.DeployError, "258.00") {
			t.Fatalf("DeployError = %q, want real target size 258.00 MiB (not fabricated limit+1)", snap.DeployError)
		}
		noticeMu.Lock()
		gotNotices := notices
		noticeMu.Unlock()
		if gotNotices != 1 {
			t.Fatalf("owner failure notices = %d, want 1", gotNotices)
		}
	})
}

// sizeCliffStateMachine drives real bootstrap size-cliff persistence and gate transitions
// (carry-over across manual Redeploy pre-Begin failures, oversized vs small Begin acceptance,
// manager restarts with unknown offline identity, queued resume pauses, concurrent deploy
// protection, package-size changes, and owner failure notifications) against an independent
// reference model.
type sizeCliffStateMachine struct {
	ctx        context.Context
	store      *memStore
	d          *Devices
	m          *Machine
	onlinePeer *rpc.Peer
	peerClose  func()

	// Independent reference model state.
	cliffActive   bool
	cliffFrom     string
	cliffInstance proto.NodeInstanceID
	cliffLimit    int64
	curVersion    string
	curInstance   proto.NodeInstanceID
	curHasGzip    bool
	curOnline     bool
	seq           int

	noticeMu     sync.Mutex
	noticed      map[string]int
	expectedSeen map[string]bool
}

func newSizeCliffStateMachine(t *rapid.T) *sizeCliffStateMachine {
	store := newMemStore()
	sm := &sizeCliffStateMachine{
		ctx:          context.Background(),
		store:        store,
		cliffLimit:   nodeupdate.LegacyMaxSize,
		curVersion:   "pre-35419-build",
		curInstance:  "inst-1",
		curOnline:    true,
		noticed:      map[string]int{},
		expectedSeen: map[string]bool{},
	}
	sm.installFreshManager(true)
	return sm
}

func (sm *sizeCliffStateMachine) installFreshManager(online bool) {
	if sm.peerClose != nil {
		sm.peerClose()
		sm.peerClose = nil
	}
	d := New(Options{Store: sm.store})
	d.cfg.AutoUpdateNodes = true
	d.opts.NodeUpdateFailed = func(machine, name, from, target string) {
		sm.noticeMu.Lock()
		sm.noticed[target]++
		sm.noticeMu.Unlock()
	}
	m := newMachine(d, MachineConfig{ID: "sm-box", Name: "SM Box", Kind: kindLink})
	m.via = kindLink
	m.online = online
	if online {
		r, w := io.Pipe()
		sm.onlinePeer = rpc.New("hub", w)
		sm.peerClose = func() {
			_ = r.Close()
			_ = w.Close()
		}
		m.peer = sm.onlinePeer
		m.info = sm.currentNodeInfo()
	} else {
		sm.onlinePeer = nil
		m.info = proto.NodeInfo{OS: "linux", Arch: "amd64", Program: nodeproto.ProgramPersonad}
	}
	d.addEntry(m)
	sm.d = d
	sm.m = m
	sm.curOnline = online
}

func (sm *sizeCliffStateMachine) currentNodeInfo() proto.NodeInfo {
	caps := []string{nodeproto.Sessions, nodeproto.NodeUpdate}
	if sm.curHasGzip {
		caps = append(caps, nodeproto.NodeUpdateGzip)
	}
	var inst *proto.NodeInstance
	if sm.curInstance != "" {
		caps = append(caps, nodeproto.NodeInstance)
		inst = &proto.NodeInstance{ID: sm.curInstance, PID: 1000, StartedAt: time.Unix(1700000000, 0).UTC()}
	}
	return proto.NodeInfo{
		OS:           "linux",
		Arch:         "amd64",
		Program:      nodeproto.ProgramPersonad,
		Version:      sm.curVersion,
		NodeUpdate:   true,
		Protocol:     nodeproto.Version,
		Capabilities: caps,
		Instance:     inst,
	}
}

func (sm *sizeCliffStateMachine) modelBlockedFor(info proto.NodeInfo, pkgSize int64) bool {
	if !sm.cliffActive {
		return false
	}
	if nodeHas(info, nodeproto.NodeUpdateGzip) {
		return false
	}
	if pkgSize > 0 && pkgSize <= sm.cliffLimit {
		return false
	}
	if sm.cliffFrom != "" && info.Version != "" {
		return info.Version == sm.cliffFrom
	}
	if sm.cliffInstance != "" && info.Instance.Valid() {
		return info.Instance.ID == sm.cliffInstance
	}
	// Without an overlapping comparable dimension (including a cliff recorded with both
	// Version and Instance unknown, or an offline/partial reconnect), keep the cliff paused
	// until gzip capability, a <=limit package, or manual Redeploy proves the node is safe.
	return true
}

func (sm *sizeCliffStateMachine) nextTarget() string {
	sm.seq++
	return fmt.Sprintf("hub-v%d", sm.seq)
}

func (sm *sizeCliffStateMachine) HitSizeCliff(t *rapid.T) {
	if !sm.curOnline || sm.curHasGzip {
		return
	}
	target := sm.nextTarget()
	auto := rapid.Bool().Draw(t, "auto")
	info := sm.currentNodeInfo()
	prior := sm.m.currentBootstrapSizeCliff(sm.ctx, info)
	rec := nodeDeployRecord{
		Target:           target,
		State:            "queued",
		Phase:            "transferring",
		At:               time.Now().UTC(),
		Auto:             auto,
		From:             info.Version,
		PreviousInstance: sm.curInstance,
	}
	if prior.active {
		rec.setBootstrapSizeCliff(prior.node, prior.limitBytes)
	}
	err := sm.m.handleBootstrapSizeCliff(sm.ctx, "", &rec, &bootstrapSizeCliffError{
		sizeBytes:  nodeupdate.LegacyMaxSize + (2 << 20),
		limitBytes: nodeupdate.LegacyMaxSize,
		target:     target,
		from:       info.Version,
		instance:   sm.curInstance,
		cause:      errors.New(nodeupdate.LegacyInvalidBeginError),
	})
	rec.State = "failed"
	rec.Phase = ""
	rec.Error = err.Error()
	if rec.BootstrapSizeCliffNode == nil || rec.BootstrapSizeCliffNode.Version != info.Version || rec.BootstrapSizeCliffNode.Instance != sm.curInstance {
		t.Fatalf("HitSizeCliff recorded node = %+v, want exact rejection identity (%q, %q)",
			rec.BootstrapSizeCliffNode, info.Version, sm.curInstance)
	}
	if err := sm.store.PutSetting(sm.ctx, sm.m.deployRecordKey(), rec); err != nil {
		t.Fatal(err)
	}
	sm.m.mu.Lock()
	sm.m.info = info
	sm.m.deployErr = rec.Error
	sm.m.recordBootstrapSizeCliffLocked(rec.bootstrapSizeCliffIdentity(), rec.BootstrapSizeCliffLimit)
	sm.m.mu.Unlock()
	if auto {
		sm.m.tellAutoUpdateFailed(sm.ctx, rec)
		sm.expectedSeen[target] = true
	}

	sm.cliffActive = true
	sm.cliffFrom = info.Version
	sm.cliffInstance = sm.curInstance
	sm.cliffLimit = nodeupdate.LegacyMaxSize
}

func (sm *sizeCliffStateMachine) ManualRedeployOutcome(t *rapid.T) {
	if !sm.curOnline {
		return
	}
	info := sm.currentNodeInfo()
	sm.m.mu.Lock()
	sm.m.info = info
	sm.m.mu.Unlock()

	target := sm.nextTarget()
	prior := sm.m.currentBootstrapSizeCliff(sm.ctx, info)
	wantPrior := sm.modelBlockedFor(info, 0)
	if prior.active != wantPrior {
		t.Fatalf("currentBootstrapSizeCliff.active = %v, want %v (cliffActive=%v from=%q inst=%q cur=%q/%q gzip=%v)",
			prior.active, wantPrior, sm.cliffActive, sm.cliffFrom, sm.cliffInstance, sm.curVersion, sm.curInstance, sm.curHasGzip)
	}

	rec := nodeDeployRecord{
		Target:           target,
		State:            "queued",
		Phase:            "transferring",
		At:               time.Now().UTC(),
		Auto:             false,
		From:             info.Version,
		PreviousInstance: sm.curInstance,
	}
	if prior.active {
		rec.setBootstrapSizeCliff(prior.node, prior.limitBytes)
	}
	if err := sm.store.PutSetting(sm.ctx, sm.m.deployRecordKey(), rec); err != nil {
		t.Fatal(err)
	}

	outcomes := []string{
		"pre_begin_failure",
		"begin_oversized_then_chunk_failed",
		"begin_small_then_chunk_failed",
		"succeeded",
	}
	if !sm.curHasGzip {
		outcomes = append(outcomes, "hit_size_cliff_again")
	}
	outcome := rapid.SampledFrom(outcomes).Draw(t, "outcome")

	switch outcome {
	case "pre_begin_failure":
		rec.State = "failed"
		rec.Phase = ""
		rec.Error = "download failed"
	case "hit_size_cliff_again":
		cliffErr := sm.m.handleBootstrapSizeCliff(sm.ctx, "", &rec, &bootstrapSizeCliffError{
			sizeBytes:  nodeupdate.LegacyMaxSize + (2 << 20),
			limitBytes: nodeupdate.LegacyMaxSize,
			target:     target,
			from:       info.Version,
			instance:   sm.curInstance,
			cause:      errors.New(nodeupdate.LegacyInvalidBeginError),
		})
		rec.State = "failed"
		rec.Phase = ""
		rec.Error = cliffErr.Error()
		if rec.BootstrapSizeCliffNode == nil || rec.BootstrapSizeCliffNode.Version != info.Version || rec.BootstrapSizeCliffNode.Instance != sm.curInstance {
			t.Fatalf("re-rejection recorded node = %+v, want exact rejection identity (%q, %q)",
				rec.BootstrapSizeCliffNode, info.Version, sm.curInstance)
		}
		sm.cliffActive = true
		sm.cliffFrom = info.Version
		sm.cliffInstance = sm.curInstance
		sm.cliffLimit = nodeupdate.LegacyMaxSize
	case "begin_oversized_then_chunk_failed":
		// Begin accepted > limitBytes: clears carried BootstrapSizeCliff.
		if rec.BootstrapSizeCliff {
			rec.clearBootstrapSizeCliff()
		}
		rec.State = "failed"
		rec.Phase = ""
		rec.Error = "chunk transfer failed"
		sm.cliffActive = false
	case "begin_small_then_chunk_failed":
		// Begin only accepted <= limitBytes: does NOT clear prior BootstrapSizeCliff.
		rec.State = "failed"
		rec.Phase = ""
		rec.Error = "small chunk transfer failed"
	case "succeeded":
		rec.State = "succeeded"
		rec.Phase = ""
		rec.Error = ""
		rec.clearBootstrapSizeCliff()
		sm.cliffActive = false
	}

	if err := sm.store.PutSetting(sm.ctx, sm.m.deployRecordKey(), rec); err != nil {
		t.Fatal(err)
	}
	sm.m.mu.Lock()
	if rec.State == "succeeded" {
		sm.m.deployErr = ""
		sm.m.clearBootstrapSizeCliffLocked()
	} else {
		sm.m.deployErr = rec.Error
		if rec.BootstrapSizeCliff {
			sm.m.recordBootstrapSizeCliffLocked(rec.bootstrapSizeCliffIdentity(), rec.BootstrapSizeCliffLimit)
		} else {
			sm.m.clearBootstrapSizeCliffLocked()
			sm.cliffActive = false
		}
	}
	sm.m.mu.Unlock()
}

func (sm *sizeCliffStateMachine) RestartManagerOffline(t *rapid.T) {
	sm.installFreshManager(false)
	// With empty Version and nil Instance after restart, a persisted cliff must remain unresolved.
	info := sm.m.info
	got := sm.m.currentBootstrapSizeCliff(sm.ctx, info)
	if sm.cliffActive && !got.active {
		t.Fatalf("after offline manager restart, currentBootstrapSizeCliff.active = false, want true")
	}
}

func (sm *sizeCliffStateMachine) OfflineQueueCheck(t *rapid.T) {
	if sm.curOnline {
		return
	}
	pkgSize := rapid.SampledFrom([]int64{0, 80 << 20, nodeupdate.LegacyMaxSize, nodeupdate.LegacyMaxSize + (2 << 20)}).Draw(t, "pkgSize")
	info := sm.m.info
	_, blocked := sm.m.autoUpdateBlockedBySizeCliff(sm.ctx, info, pkgSize)
	wantBlocked := sm.modelBlockedFor(info, pkgSize)
	if blocked != wantBlocked {
		t.Fatalf("offline autoUpdateBlockedBySizeCliff(pkgSize=%d) = %v, want %v", pkgSize, blocked, wantBlocked)
	}
}

func (sm *sizeCliffStateMachine) QueuedResumePause(t *rapid.T) {
	if !sm.curOnline {
		return
	}
	info := sm.currentNodeInfo()
	sm.m.mu.Lock()
	sm.m.info = info
	sm.m.mu.Unlock()

	pkgSize := rapid.SampledFrom([]int64{0, 128 << 20, nodeupdate.LegacyMaxSize + (2 << 20)}).Draw(t, "pkgSize")
	auto := rapid.Bool().Draw(t, "auto")
	concurrent := rapid.Bool().Draw(t, "concurrent")
	target := sm.nextTarget()

	prior := sm.m.currentBootstrapSizeCliff(sm.ctx, info)
	queued := nodeDeployRecord{
		Target:           target,
		State:            "queued",
		Phase:            "waiting_idle",
		At:               time.Now().UTC(),
		Auto:             auto,
		From:             info.Version,
		PreviousInstance: sm.curInstance,
	}
	if prior.active {
		queued.setBootstrapSizeCliff(prior.node, prior.limitBytes)
	}
	if err := sm.store.PutSetting(sm.ctx, sm.m.deployRecordKey(), queued); err != nil {
		t.Fatal(err)
	}
	if !prior.active {
		sm.cliffActive = false
	}

	if concurrent {
		sm.m.mu.Lock()
		sm.m.deploying = true
		sm.m.deployPhase = "transferring"
		sm.m.deployErr = ""
		sm.m.mu.Unlock()
		defer func() {
			sm.m.mu.Lock()
			sm.m.deploying = false
			sm.m.deployPhase = ""
			sm.m.mu.Unlock()
		}()
	}

	limit, blocked := sm.m.queuedRecordBlockedBySizeCliff(info, queued, pkgSize)
	wantBlocked := sm.modelBlockedFor(info, pkgSize)
	if blocked != wantBlocked {
		t.Fatalf("queuedRecordBlockedBySizeCliff(pkgSize=%d) = %v, want %v", pkgSize, blocked, wantBlocked)
	}

	paused := sm.m.pauseQueuedSizeCliffRecord(sm.ctx, sm.onlinePeer, info, queued, limit, pkgSize)
	wantPaused := !concurrent && pkgSize > 0 && wantBlocked
	if paused != wantPaused {
		t.Fatalf("pauseQueuedSizeCliffRecord(concurrent=%v pkgSize=%d blocked=%v) = %v, want %v",
			concurrent, pkgSize, wantBlocked, paused, wantPaused)
	}

	var stored nodeDeployRecord
	found, err := sm.store.Setting(sm.ctx, sm.m.deployRecordKey(), &stored)
	if err != nil || !found {
		t.Fatalf("load stored record: found=%v err=%v", found, err)
	}
	if wantPaused {
		if stored.State != "failed" || !stored.BootstrapSizeCliff {
			t.Fatalf("paused record = %+v, want failed with BootstrapSizeCliff=true", stored)
		}
		if stored.bootstrapSizeCliffIdentity() != prior.node {
			t.Fatalf("paused record cliff node = %+v, want preserved %+v", stored.bootstrapSizeCliffIdentity(), prior.node)
		}
		wantSizeText := formatSizeMiB(pkgSize)
		if !strings.Contains(stored.Error, wantSizeText) {
			t.Fatalf("paused record error = %q, want real size %s", stored.Error, wantSizeText)
		}
		if auto {
			sm.expectedSeen[target] = true
		}
	} else {
		if stored.State != "queued" || stored.Target != target {
			t.Fatalf("non-paused record mutated unexpectedly: %+v", stored)
		}
	}
}

func (sm *sizeCliffStateMachine) ReconnectOrUpgrade(t *rapid.T) {
	sm.curVersion = rapid.SampledFrom([]string{"", "pre-35419-build", "mid-512m-build"}).Draw(t, "version")
	sm.curInstance = proto.NodeInstanceID(rapid.SampledFrom([]string{"", "inst-1", "inst-2"}).Draw(t, "instance"))
	sm.curHasGzip = rapid.Bool().Draw(t, "hasGzip")
	sm.installFreshManager(true)

	// Hydrate in-memory cliff from store on reconnect through the real nodeUpdateConnected path
	// when the persisted record is failed.
	var rec nodeDeployRecord
	if found, err := sm.store.Setting(sm.ctx, sm.m.deployRecordKey(), &rec); err == nil && found && rec.State == "failed" {
		sm.m.nodeUpdateConnected(sm.ctx, sm.onlinePeer, sm.m.info)
	}
}

func (sm *sizeCliffStateMachine) Check(t *rapid.T) {
	info := sm.m.info
	for _, pkgSize := range []int64{80 << 20, nodeupdate.LegacyMaxSize, nodeupdate.LegacyMaxSize + (2 << 20)} {
		_, got := sm.m.autoUpdateBlockedBySizeCliff(sm.ctx, info, pkgSize)
		want := sm.modelBlockedFor(info, pkgSize)
		if got != want {
			t.Fatalf("Check: autoUpdateBlockedBySizeCliff(pkgSize=%d online=%v cur=%q/%q gzip=%v cliff=%v from=%q inst=%q) = %v, want %v",
				pkgSize, sm.curOnline, info.Version, sm.curInstance, sm.curHasGzip, sm.cliffActive, sm.cliffFrom, sm.cliffInstance, got, want)
		}
	}
	sm.noticeMu.Lock()
	defer sm.noticeMu.Unlock()
	for target, count := range sm.noticed {
		if count > 1 {
			t.Fatalf("duplicate owner notice for target %q: count=%d", target, count)
		}
		if !sm.expectedSeen[target] {
			t.Fatalf("unexpected owner notice for target %q", target)
		}
	}
	for target := range sm.expectedSeen {
		if sm.noticed[target] != 1 {
			t.Fatalf("missing owner notice for auto failed target %q: got %d", target, sm.noticed[target])
		}
	}
}

func TestBootstrapSizeCliffStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sm := newSizeCliffStateMachine(t)
		defer func() {
			if sm.peerClose != nil {
				sm.peerClose()
			}
		}()
		t.Repeat(rapid.StateMachineActions(sm))
	})
}

func attachSizeCliffPeer(t *testing.T, d *Devices, m *Machine, maxSize int64) (context.Context, *legacySizeCliffNode) {
	t.Helper()
	n := &legacySizeCliffNode{maxSize: maxSize, machine: m}
	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	m.peer = rpc.New("hub", nodeIn)
	nodePeer := rpc.New("node", hubIn)
	m.peer.OnEvent = m.onEvent
	nodePeer.OnRequest = n.handle
	ctx, cancel := context.WithCancel(context.Background())
	d.mu.Lock()
	d.ctx = ctx
	d.mu.Unlock()
	t.Cleanup(func() {
		cancel()
		_ = toNode.Close()
		_ = toHub.Close()
		_ = nodeIn.Close()
		_ = hubIn.Close()
	})
	go m.peer.Serve(ctx, toHub)
	go nodePeer.Serve(ctx, toNode)
	return ctx, n
}

// Verifies that BootstrapSizeCliffNode separates the stranded cliff node identity from
// nodeDeployRecord.From/PreviousInstance across carried attempts, actual re-rejections,
// persistence reloads, reconnects, queued pauses, and legacy record reads.
func TestBootstrapSizeCliffIdentityAndReRejection(t *testing.T) {
	t.Run("carried-state-re-rejects-with-unknown-version-reloads-and-stays-paused", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		initialInfo := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-old",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "re-reject-ver", Name: "ReReject Ver", Kind: kindLink}, initialInfo, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"
		store := d.opts.Store

		// Step 1: initial cliff recorded for (pre-35419-old, "").
		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "initial size cliff recorded", func() bool {
			return n.calls() == 1 && !m.snapshot().Deploying && strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		})

		var initialRec nodeDeployRecord
		if found, err := store.Setting(context.Background(), m.deployRecordKey(), &initialRec); err != nil || !found {
			t.Fatalf("load initial record: found=%v err=%v", found, err)
		}
		if initialRec.BootstrapSizeCliffNode == nil || initialRec.BootstrapSizeCliffNode.Version != "pre-35419-old" || initialRec.BootstrapSizeCliffNode.Instance != "" {
			t.Fatalf("initial BootstrapSizeCliffNode = %+v, want {pre-35419-old \"\"}", initialRec.BootstrapSizeCliffNode)
		}

		// Step 2: node now presents empty Version with a concrete stranded instance inst-re-reject.
		// Because Version is omitted while prior cliff recorded Version="pre-35419-old" (and no Instance),
		// currentBootstrapSizeCliff is active and the manual Redeploy carries the old cliff state,
		// then hits an actual rejection at node.update.begin. The persisted cliff node must be anchored
		// to the rejection-moment identity ("", "inst-re-reject") without backfilling "pre-35419-old".
		reRejectInfo := initialInfo
		reRejectInfo.Version = ""
		reRejectInfo.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
		reRejectInfo.Instance = &proto.NodeInstance{ID: "inst-re-reject", PID: 1002, StartedAt: time.Now().UTC()}
		m.mu.Lock()
		m.info = reRejectInfo
		m.mu.Unlock()
		if prior := m.currentBootstrapSizeCliff(context.Background(), reRejectInfo); !prior.active || prior.node != (bootstrapSizeCliffNode{Version: "pre-35419-old"}) {
			t.Fatalf("expected carried prior cliff before re-rejection, got %+v", prior)
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("manual startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err == nil || !strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("manual Redeploy err = %v, want %s", err, nodeupdate.CodeBootstrapSizeCliff)
		}
		if got := n.calls(); got != 2 {
			t.Fatalf("beginCalls after manual re-rejection = %d, want 2", got)
		}

		var reRejectedRec nodeDeployRecord
		if found, err := store.Setting(context.Background(), m.deployRecordKey(), &reRejectedRec); err != nil || !found {
			t.Fatalf("load re-rejected record: found=%v err=%v", found, err)
		}
		if !reRejectedRec.BootstrapSizeCliff || reRejectedRec.BootstrapSizeCliffNode == nil {
			t.Fatalf("re-rejected record missing BootstrapSizeCliffNode: %+v", reRejectedRec)
		}
		if reRejectedRec.BootstrapSizeCliffNode.Version != "" || reRejectedRec.BootstrapSizeCliffNode.Instance != "inst-re-reject" {
			t.Fatalf("re-rejected BootstrapSizeCliffNode = %+v, want {Version:\"\" Instance:\"inst-re-reject\"}", reRejectedRec.BootstrapSizeCliffNode)
		}

		// Step 3: persistence reload into a fresh manager/machine attached to the same store.
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+8192)
		d2 := newTestDevices(t)
		d2.opts.Store = store
		d2.cfg.AutoUpdateNodes = true
		d2.cfg.HubVersion = "hub-v2"
		m2 := newMachine(d2, MachineConfig{ID: "re-reject-ver", Name: "ReReject Ver", Kind: kindLink})
		m2.deployRetry = 5 * time.Millisecond
		m2.online = true
		m2.via = kindLink
		// Step 4: reconnect reports a different version string on the SAME stranded instance.
		// If "pre-35419-old" had polluted BootstrapSizeCliffNode.Version, this would falsely
		// compare "pre-35419-renamed" != "pre-35419-old" and prematurely release the pause.
		reconnectInfo := initialInfo
		reconnectInfo.Version = "pre-35419-renamed"
		reconnectInfo.Instance = &proto.NodeInstance{ID: "inst-re-reject", PID: 1002, StartedAt: time.Now().UTC()}
		m2.info = reconnectInfo
		d2.addEntry(m2)
		ctx2, n2 := attachSizeCliffPeer(t, d2, m2, nodeupdate.LegacyMaxSize)

		m2.nodeUpdateConnected(ctx2, m2.peer, reconnectInfo)
		m2.updateOnConnect(ctx2)
		d2.updateNodes(ctx2)
		if got := n2.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times after reload+reconnect on stranded inst-re-reject, want 0", got)
		}
		if !strings.Contains(m2.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("DeployError after reload+reconnect = %q, want %s", m2.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		}

		// Step 5: once the node actually moves to a new instance on a 512 MiB build, auto-update resumes.
		n2.mu.Lock()
		n2.maxSize = nodeupdate.MaxSize
		n2.resumeTailBytes = 4096
		n2.targetToSwap = "hub-v2"
		n2.nextInstanceID = "inst-upgraded-final"
		n2.mu.Unlock()
		upgradedInfo := reconnectInfo
		upgradedInfo.Version = "post-35419-512m"
		upgradedInfo.Instance = &proto.NodeInstance{ID: "inst-upgraded-2", PID: 2002, StartedAt: time.Now().UTC()}
		m2.mu.Lock()
		m2.info = upgradedInfo
		m2.mu.Unlock()
		m2.updateOnConnect(ctx2)
		eventually(t, 15*time.Second, "auto-update resumes after upgrading off inst-re-reject", func() bool {
			return n2.confirms() == 1 && !m2.snapshot().Deploying && m2.snapshot().DeployError == ""
		})
	})

	t.Run("carried-state-re-rejects-with-unknown-instance-reloads-and-stays-paused", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		// Step 1: initial cliff recorded with unknown Version and known Instance="inst-old-1".
		initialInfo := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "re-reject-inst", Name: "ReReject Inst", Kind: kindLink}, initialInfo, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"
		store := d.opts.Store

		run1, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("first startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run1); err == nil || !strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("first deploy err = %v, want %s", err, nodeupdate.CodeBootstrapSizeCliff)
		}

		// Step 2: node reconnects with known Version="pre-35419-v2" and nil Instance (unresolved
		// against prior Instance="inst-old-1", so prior cliff is carried), then actually rejects.
		reRejectInfo := initialInfo
		reRejectInfo.Version = "pre-35419-v2"
		reRejectInfo.Instance = nil
		m.mu.Lock()
		m.info = reRejectInfo
		m.mu.Unlock()
		if prior := m.currentBootstrapSizeCliff(context.Background(), reRejectInfo); !prior.active || prior.node != (bootstrapSizeCliffNode{Instance: "inst-old-1"}) {
			t.Fatalf("expected carried prior cliff before re-rejection, got %+v", prior)
		}

		run2, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("second startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run2); err == nil || !strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("second deploy err = %v, want %s", err, nodeupdate.CodeBootstrapSizeCliff)
		}
		if got := n.calls(); got != 2 {
			t.Fatalf("beginCalls = %d, want 2", got)
		}

		var reRejectedRec nodeDeployRecord
		if found, err := store.Setting(context.Background(), m.deployRecordKey(), &reRejectedRec); err != nil || !found {
			t.Fatalf("load re-rejected record: found=%v err=%v", found, err)
		}
		if reRejectedRec.BootstrapSizeCliffNode == nil || reRejectedRec.BootstrapSizeCliffNode.Version != "pre-35419-v2" || reRejectedRec.BootstrapSizeCliffNode.Instance != "" {
			t.Fatalf("re-rejected BootstrapSizeCliffNode = %+v, want {Version:\"pre-35419-v2\" Instance:\"\"}", reRejectedRec.BootstrapSizeCliffNode)
		}

		// Step 3: persistence reload + reconnect with omitted Version and a different Instance.
		// If "inst-old-1" had polluted BootstrapSizeCliffNode.Instance, comparing
		// "inst-other-2" != "inst-old-1" would prematurely release the pause.
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+8192)
		d2 := newTestDevices(t)
		d2.opts.Store = store
		d2.cfg.AutoUpdateNodes = true
		d2.cfg.HubVersion = "hub-v2"
		m2 := newMachine(d2, MachineConfig{ID: "re-reject-inst", Name: "ReReject Inst", Kind: kindLink})
		m2.deployRetry = 5 * time.Millisecond
		m2.online = true
		m2.via = kindLink
		reconnectInfo := initialInfo
		reconnectInfo.Version = ""
		reconnectInfo.Instance = &proto.NodeInstance{ID: "inst-other-2", PID: 1003, StartedAt: time.Now().UTC()}
		m2.info = reconnectInfo
		d2.addEntry(m2)
		ctx2, n2 := attachSizeCliffPeer(t, d2, m2, nodeupdate.LegacyMaxSize)

		m2.nodeUpdateConnected(ctx2, m2.peer, reconnectInfo)
		m2.updateOnConnect(ctx2)
		d2.updateNodes(ctx2)
		if got := n2.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times after reload+reconnect with omitted version, want 0", got)
		}
	})

	t.Run("carried-full-identity-re-rejects-with-same-version-and-unknown-instance-stays-paused", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		// Step 1: initial cliff recorded for full identity (pre-35419-old, inst-old-1).
		initialInfo := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-old",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "re-reject-full-to-ver", Name: "ReReject FullToVer", Kind: kindLink}, initialInfo, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"
		store := d.opts.Store

		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "initial cliff recorded", func() bool {
			return n.calls() == 1 && !m.snapshot().Deploying && strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		})

		// Step 2: node presents same Version="pre-35419-old" with nil Instance, carries old full
		// identity, and actually rejects at node.update.begin. Must save (pre-35419-old, "").
		reRejectInfo := initialInfo
		reRejectInfo.Instance = nil
		m.mu.Lock()
		m.info = reRejectInfo
		m.mu.Unlock()
		if prior := m.currentBootstrapSizeCliff(context.Background(), reRejectInfo); !prior.active || prior.node != (bootstrapSizeCliffNode{Version: "pre-35419-old", Instance: "inst-old-1"}) {
			t.Fatalf("expected carried full cliff before re-rejection, got %+v", prior)
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err == nil || !strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("manual Redeploy err = %v, want %s", err, nodeupdate.CodeBootstrapSizeCliff)
		}
		var reRejectedRec nodeDeployRecord
		if found, err := store.Setting(context.Background(), m.deployRecordKey(), &reRejectedRec); err != nil || !found {
			t.Fatalf("load re-rejected record: found=%v err=%v", found, err)
		}
		if reRejectedRec.BootstrapSizeCliffNode == nil || *reRejectedRec.BootstrapSizeCliffNode != (bootstrapSizeCliffNode{Version: "pre-35419-old"}) {
			t.Fatalf("re-rejected BootstrapSizeCliffNode = %+v, want {Version:\"pre-35419-old\" Instance:\"\"}", reRejectedRec.BootstrapSizeCliffNode)
		}

		// Step 3: reload + reconnect with ("", "inst-other-2"): must stay paused because
		// Instance is "" (unknown) rather than stale "inst-old-1".
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+8192)
		d2 := newTestDevices(t)
		d2.opts.Store = store
		d2.cfg.AutoUpdateNodes = true
		d2.cfg.HubVersion = "hub-v2"
		m2 := newMachine(d2, MachineConfig{ID: "re-reject-full-to-ver", Name: "ReReject FullToVer", Kind: kindLink})
		m2.deployRetry = 5 * time.Millisecond
		m2.online = true
		m2.via = kindLink
		reconnectInfo := initialInfo
		reconnectInfo.Version = ""
		reconnectInfo.Instance = &proto.NodeInstance{ID: "inst-other-2", PID: 1004, StartedAt: time.Now().UTC()}
		m2.info = reconnectInfo
		d2.addEntry(m2)
		ctx2, n2 := attachSizeCliffPeer(t, d2, m2, nodeupdate.LegacyMaxSize)

		m2.nodeUpdateConnected(ctx2, m2.peer, reconnectInfo)
		if _, blocked := m2.autoUpdateBlockedBySizeCliff(ctx2, reconnectInfo, nodeupdate.LegacyMaxSize+8192); !blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = false after reload+reconnect with omitted version, want true")
		}
		m2.updateOnConnect(ctx2)
		d2.updateNodes(ctx2)
		if got := n2.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times, want 0", got)
		}
	})

	t.Run("re-rejection-with-both-dimensions-unknown-survives-json-reload", func(t *testing.T) {
		rec := nodeDeployRecord{
			Target:           "hub-v1",
			State:            "failed",
			From:             "stale-attempt-from",
			PreviousInstance: "stale-attempt-inst",
		}
		rec.setBootstrapSizeCliff(bootstrapSizeCliffNode{}, nodeupdate.LegacyMaxSize)
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var decoded nodeDeployRecord
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if decoded.BootstrapSizeCliffNode == nil {
			t.Fatalf("decoded BootstrapSizeCliffNode = nil after JSON round-trip (%s), want non-nil empty struct", raw)
		}
		if got := decoded.bootstrapSizeCliffIdentity(); got != (bootstrapSizeCliffNode{}) {
			t.Fatalf("decoded bootstrapSizeCliffIdentity = %+v, want empty (not falling back to From/PreviousInstance)", got)
		}
		// Reconnecting with known version/instance without gzip and oversized package must stay blocked.
		knownOld := proto.NodeInfo{
			Version:      "pre-35419-old",
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		if !isBlockedByBootstrapSizeCliff(knownOld, decoded, nodeupdate.LegacyMaxSize+4096) {
			t.Fatal("empty cliff node failed to block known old node on oversized package")
		}
		if isBlockedByBootstrapSizeCliff(knownOld, decoded, nodeupdate.LegacyMaxSize) {
			t.Fatal("empty cliff node blocked a <=limit package")
		}
		upgradedGzip := knownOld
		upgradedGzip.Capabilities = append(append([]string(nil), knownOld.Capabilities...), nodeproto.NodeUpdateGzip)
		if isBlockedByBootstrapSizeCliff(upgradedGzip, decoded, nodeupdate.LegacyMaxSize+4096) {
			t.Fatal("empty cliff node blocked an upgraded node announcing gzip capability")
		}
	})

	t.Run("re-rejection-with-both-dimensions-unknown-stays-paused-after-reload-and-unblocks-safely", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		// Step 1: initial cliff recorded for known (pre-35419-old, inst-old-1).
		initialInfo := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-old",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "re-reject-both-unknown", Name: "ReReject BothUnknown", Kind: kindLink}, initialInfo, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"
		store := d.opts.Store

		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "initial cliff recorded", func() bool {
			return n.calls() == 1 && !m.snapshot().Deploying && strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		})

		// Step 2: manual Redeploy runs while BOTH Version and Instance are unknown and actually
		// rejects at node.update.begin. Must persist genuine empty identity {} (not nil, not stale).
		unknownInfo := initialInfo
		unknownInfo.Version = ""
		unknownInfo.Instance = nil
		m.mu.Lock()
		m.info = unknownInfo
		m.mu.Unlock()
		if prior := m.currentBootstrapSizeCliff(context.Background(), unknownInfo); !prior.active || prior.node != (bootstrapSizeCliffNode{Version: "pre-35419-old", Instance: "inst-old-1"}) {
			t.Fatalf("expected carried full cliff before doubly-unknown re-rejection, got %+v", prior)
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("manual startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err == nil || !strings.Contains(err.Error(), nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("manual Redeploy err = %v, want %s", err, nodeupdate.CodeBootstrapSizeCliff)
		}
		if got := n.calls(); got != 2 {
			t.Fatalf("beginCalls after doubly-unknown re-rejection = %d, want 2", got)
		}

		var persistedRec nodeDeployRecord
		if found, err := store.Setting(context.Background(), m.deployRecordKey(), &persistedRec); err != nil || !found {
			t.Fatalf("load doubly-unknown record: found=%v err=%v", found, err)
		}
		if !persistedRec.BootstrapSizeCliff || persistedRec.BootstrapSizeCliffNode == nil {
			t.Fatalf("persisted record missing non-nil BootstrapSizeCliffNode: %+v", persistedRec)
		}
		if *persistedRec.BootstrapSizeCliffNode != (bootstrapSizeCliffNode{}) {
			t.Fatalf("persisted BootstrapSizeCliffNode = %+v, want empty {}", persistedRec.BootstrapSizeCliffNode)
		}

		clonePersistedStore := func(t *testing.T) *memStore {
			t.Helper()
			s := newMemStore()
			if err := s.PutSetting(context.Background(), m.deployRecordKey(), persistedRec); err != nil {
				t.Fatal(err)
			}
			return s
		}

		// Step 3: persistence reload + same old node reconnects reporting original Version and Instance
		// without gzip while package is still oversized (>256 MiB): auto-update gate must fire 0 Begins.
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+8192)
		d2 := newTestDevices(t)
		d2.opts.Store = clonePersistedStore(t)
		d2.cfg.AutoUpdateNodes = true
		d2.cfg.HubVersion = "hub-v2"
		m2 := newMachine(d2, MachineConfig{ID: "re-reject-both-unknown", Name: "ReReject BothUnknown", Kind: kindLink})
		m2.deployRetry = 5 * time.Millisecond
		m2.online = true
		m2.via = kindLink
		m2.info = initialInfo
		d2.addEntry(m2)
		ctx2, n2 := attachSizeCliffPeer(t, d2, m2, nodeupdate.LegacyMaxSize)

		m2.nodeUpdateConnected(ctx2, m2.peer, initialInfo)
		if _, blocked := m2.autoUpdateBlockedBySizeCliff(ctx2, initialInfo, nodeupdate.LegacyMaxSize+8192); !blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = false after doubly-unknown reload + original identity reconnect, want true")
		}
		m2.updateOnConnect(ctx2)
		d2.updateNodes(ctx2)
		if got := n2.calls(); got != 0 {
			t.Fatalf("node.update.begin called %d times after doubly-unknown reload + reconnect, want 0", got)
		}
		if !strings.Contains(m2.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff) {
			t.Fatalf("DeployError after reload + reconnect = %q, want %s", m2.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		}

		// Step 4a (positive control — small package <= 256 MiB): unblocks automatically even from {}.
		smallBinDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", smallBinDir)
		writeSparseNodeBinary(t, smallBinDir, "hub-v3-small", 0)
		dSmall := newTestDevices(t)
		dSmall.opts.Store = clonePersistedStore(t)
		dSmall.cfg.AutoUpdateNodes = true
		dSmall.cfg.HubVersion = "hub-v3-small"
		mSmall := newMachine(dSmall, MachineConfig{ID: "re-reject-both-unknown", Name: "ReReject BothUnknown", Kind: kindLink})
		mSmall.deployRetry = 5 * time.Millisecond
		mSmall.online = true
		mSmall.via = kindLink
		mSmall.info = initialInfo
		dSmall.addEntry(mSmall)
		ctxSmall, nSmall := attachSizeCliffPeer(t, dSmall, mSmall, nodeupdate.LegacyMaxSize)
		nSmall.targetToSwap = "hub-v3-small"
		nSmall.nextInstanceID = "inst-small-upgraded"

		mSmall.nodeUpdateConnected(ctxSmall, mSmall.peer, initialInfo)
		if _, blocked := mSmall.autoUpdateBlockedBySizeCliff(ctxSmall, initialInfo, 4<<20); blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = true for <=limit small package, want false")
		}
		mSmall.updateOnConnect(ctxSmall)
		eventually(t, 15*time.Second, "small package unblocks doubly-unknown cliff automatically", func() bool {
			return nSmall.confirms() == 1 && !mSmall.snapshot().Deploying && mSmall.snapshot().DeployError == ""
		})

		// Step 4b (positive control — upgraded node announcing gzip capability): unblocks automatically
		// on an oversized (>limit) package. First verify the exact 256 MiB persisted cliff unblocks for
		// the gzip-capable node while still blocking the original non-gzip node, then run a live
		// end-to-end auto-update with a >limit binary so gzip compression stays fast under -race.
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		upgradedGzipInfo := initialInfo
		upgradedGzipInfo.Version = "post-38728-gzip"
		upgradedGzipInfo.Capabilities = append(append([]string(nil), initialInfo.Capabilities...), nodeproto.NodeUpdateGzip)
		upgradedGzipInfo.Instance = &proto.NodeInstance{ID: "inst-gzip-2", PID: 2002, StartedAt: time.Now().UTC()}
		if _, blocked := m2.autoUpdateBlockedBySizeCliff(ctx2, upgradedGzipInfo, nodeupdate.LegacyMaxSize+8192); blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = true for upgraded gzip-capable node on 256 MiB cliff, want false")
		}

		gzipBinDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", gzipBinDir)
		const gzipTestLimit int64 = 1 << 20
		gzipOversizedBin := writeSparseNodeBinary(t, gzipBinDir, "hub-v2-gzip", 2<<20)
		gzipOversizedSize := fileSize(gzipOversizedBin)
		if gzipOversizedSize <= gzipTestLimit {
			t.Fatalf("gzipOversizedSize = %d, want > %d", gzipOversizedSize, gzipTestLimit)
		}
		gzipStore := newMemStore()
		gzipRec := persistedRec
		gzipRec.BootstrapSizeCliffLimit = gzipTestLimit
		if err := gzipStore.PutSetting(context.Background(), m.deployRecordKey(), gzipRec); err != nil {
			t.Fatal(err)
		}
		dGzip := newTestDevices(t)
		dGzip.opts.Store = gzipStore
		dGzip.cfg.AutoUpdateNodes = true
		dGzip.cfg.HubVersion = "hub-v2-gzip"
		mGzip := newMachine(dGzip, MachineConfig{ID: "re-reject-both-unknown", Name: "ReReject BothUnknown", Kind: kindLink})
		mGzip.deployRetry = 5 * time.Millisecond
		mGzip.online = true
		mGzip.via = kindLink
		mGzip.info = upgradedGzipInfo
		dGzip.addEntry(mGzip)
		ctxGzip, nGzip := attachSizeCliffPeer(t, dGzip, mGzip, nodeupdate.MaxSize)
		nGzip.targetToSwap = "hub-v2-gzip"
		nGzip.nextInstanceID = "inst-gzip-final"

		mGzip.nodeUpdateConnected(ctxGzip, mGzip.peer, upgradedGzipInfo)
		if _, blocked := mGzip.autoUpdateBlockedBySizeCliff(ctxGzip, initialInfo, gzipOversizedSize); !blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = false for non-gzip node on >limit binary, want true")
		}
		if _, blocked := mGzip.autoUpdateBlockedBySizeCliff(ctxGzip, upgradedGzipInfo, gzipOversizedSize); blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = true for upgraded gzip-capable node, want false")
		}
		mGzip.updateOnConnect(ctxGzip)
		eventually(t, 15*time.Second, "upgraded gzip node unblocks doubly-unknown cliff automatically", func() bool {
			return nGzip.confirms() == 1 && !mGzip.snapshot().Deploying && mGzip.snapshot().DeployError == ""
		})
		t.Setenv("PERSONA_NODE_BINARIES", binDir)

		// Step 4c (positive control — manual Redeploy against upgraded 512 MiB node without gzip):
		// proves doubly-unknown {} never permanently deadlocks an intermediate upgraded build.
		dManual := newTestDevices(t)
		dManual.opts.Store = clonePersistedStore(t)
		dManual.cfg.AutoUpdateNodes = true
		dManual.cfg.HubVersion = "hub-v2"
		mManual := newMachine(dManual, MachineConfig{ID: "re-reject-both-unknown", Name: "ReReject BothUnknown", Kind: kindLink})
		mManual.deployRetry = 5 * time.Millisecond
		mManual.online = true
		mManual.via = kindLink
		mid512Info := initialInfo
		mid512Info.Version = "post-35419-512m"
		mid512Info.Instance = &proto.NodeInstance{ID: "inst-mid-512", PID: 2003, StartedAt: time.Now().UTC()}
		mManual.info = mid512Info
		dManual.addEntry(mManual)
		ctxManual, nManual := attachSizeCliffPeer(t, dManual, mManual, nodeupdate.MaxSize)
		nManual.resumeTailBytes = 4096
		nManual.targetToSwap = "hub-v2"
		nManual.nextInstanceID = "inst-mid-final"

		mManual.nodeUpdateConnected(ctxManual, mManual.peer, mid512Info)
		runManual, err := mManual.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("manual Redeploy on upgraded 512 MiB node: %v", err)
		}
		if err := mManual.waitDeploy(ctxManual, runManual); err != nil {
			t.Fatalf("manual Redeploy waitDeploy: %v", err)
		}
		if nManual.confirms() != 1 || mManual.snapshot().DeployError != "" {
			t.Fatalf("manual Redeploy confirms=%d deployErr=%q, want confirms=1 deployErr=\"\"", nManual.confirms(), mManual.snapshot().DeployError)
		}
	})

	t.Run("legacy-record-without-cliff-node-stays-compatible-and-does-not-poison-on-reconnect", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v2", nodeupdate.LegacyMaxSize+4096)

		store := newMemStore()
		// Legacy persisted record: no BootstrapSizeCliffNode field, only From="" and PreviousInstance="inst-old-1".
		legacyRec := nodeDeployRecord{
			Target:                  "hub-v1",
			State:                   "failed",
			Error:                   i18n.Err("devices-deploy.bootstrap_size_cliff", i18n.Args{"limit": "256", "size": "258.00"}).Error(),
			At:                      time.Now().UTC(),
			Auto:                    true,
			From:                    "",
			PreviousInstance:        "inst-old-1",
			BootstrapSizeCliff:      true,
			BootstrapSizeCliffLimit: nodeupdate.LegacyMaxSize,
		}
		if err := store.PutSetting(context.Background(), "node.deploy.legacy-compat", legacyRec); err != nil {
			t.Fatal(err)
		}

		// Reconnect with a DIFFERENT instance inst-upgraded-2: nodeUpdateConnected must hydrate
		// the legacy record's inst-old-1 without overwriting it with inst-upgraded-2.
		d := newTestDevices(t)
		d.opts.Store = store
		d.cfg.AutoUpdateNodes = true
		d.cfg.HubVersion = "hub-v2"
		m := newMachine(d, MachineConfig{ID: "legacy-compat", Name: "Legacy Compat", Kind: kindLink})
		m.deployRetry = 5 * time.Millisecond
		m.online = true
		m.via = kindLink
		upgradedInfo := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "mid-512m-build",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-upgraded-2", PID: 2001, StartedAt: time.Now().UTC()},
		}
		m.info = upgradedInfo
		d.addEntry(m)
		ctx, n := attachSizeCliffPeer(t, d, m, nodeupdate.MaxSize)
		n.resumeTailBytes = 4096
		n.targetToSwap = "hub-v2"
		n.nextInstanceID = "inst-final-3"

		m.nodeUpdateConnected(ctx, m.peer, upgradedInfo)
		if _, blocked := m.autoUpdateBlockedBySizeCliff(ctx, upgradedInfo, nodeupdate.LegacyMaxSize+4096); blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = true for upgraded instance inst-upgraded-2, want false")
		}
		// Original stranded instance must still match the legacy record.
		strandedInfo := upgradedInfo
		strandedInfo.Instance = &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()}
		if _, blocked := m.autoUpdateBlockedBySizeCliff(ctx, strandedInfo, nodeupdate.LegacyMaxSize+4096); !blocked {
			t.Fatal("autoUpdateBlockedBySizeCliff = false for legacy stranded inst-old-1, want true")
		}

		m.updateOnConnect(ctx)
		eventually(t, 15*time.Second, "upgraded instance unblocks and succeeds against legacy record", func() bool {
			return n.confirms() == 1 && !m.snapshot().Deploying && m.snapshot().DeployError == ""
		})
	})

	t.Run("pre-begin-failure-and-queued-pause-keep-carried-cliff-node-unpolluted", func(t *testing.T) {
		binDir := t.TempDir()
		t.Setenv("PERSONA_NODE_BINARIES", binDir)
		t.Setenv("PERSONA_NODE_BUNDLED", "")
		writeSparseNodeBinary(t, binDir, "hub-v1", nodeupdate.LegacyMaxSize+4096)

		info := proto.NodeInfo{
			Hostname:     "legacy-linux",
			OS:           "linux",
			Arch:         "amd64",
			Program:      nodeproto.ProgramPersonad,
			Version:      "pre-35419-old",
			NodeUpdate:   true,
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance},
			Instance:     &proto.NodeInstance{ID: "inst-old-1", PID: 1001, StartedAt: time.Now().UTC()},
		}
		d, m, n := setupSizeCliffMachine(t, MachineConfig{ID: "pre-begin-keep", Name: "PreBegin Keep", Kind: kindLink}, info, nodeupdate.LegacyMaxSize)
		d.cfg.HubVersion = "hub-v1"

		// Hit cliff on (pre-35419-old, inst-old-1).
		m.updateOnConnect(context.Background())
		eventually(t, 15*time.Second, "initial cliff recorded", func() bool {
			return n.calls() == 1 && !m.snapshot().Deploying && strings.Contains(m.snapshot().DeployError, nodeupdate.CodeBootstrapSizeCliff)
		})

		// Reconnect with same stranded Version="pre-35419-old" and a new Instance="inst-other-2",
		// then fail manual Redeploy pre-Begin. Carried BootstrapSizeCliffNode must remain
		// {pre-35419-old, inst-old-1} while the attempt records its own PreviousInstance="inst-other-2".
		n.mu.Lock()
		n.customSessions = func() (any, error) { return nil, errors.New("temporary disconnect") }
		n.mu.Unlock()
		partialInfo := info
		partialInfo.Instance = &proto.NodeInstance{ID: "inst-other-2", PID: 1002, StartedAt: time.Now().UTC()}
		m.mu.Lock()
		m.info = partialInfo
		m.mu.Unlock()
		if prior := m.currentBootstrapSizeCliff(context.Background(), partialInfo); !prior.active || prior.node != (bootstrapSizeCliffNode{Version: "pre-35419-old", Instance: "inst-old-1"}) {
			t.Fatalf("expected carried prior cliff before pre-Begin failure, got %+v", prior)
		}

		run, err := m.startDeployOf(false, false)
		if err != nil {
			t.Fatalf("startDeployOf: %v", err)
		}
		if err := m.waitDeploy(context.Background(), run); err == nil {
			t.Fatal("expected pre-Begin sessions.list error")
		}
		var saved nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &saved); err != nil || !found {
			t.Fatalf("load record: found=%v err=%v", found, err)
		}
		if saved.From != "pre-35419-old" || saved.PreviousInstance != "inst-other-2" {
			t.Fatalf("attempt identity = (%q, %q), want (\"pre-35419-old\", \"inst-other-2\")", saved.From, saved.PreviousInstance)
		}
		if saved.BootstrapSizeCliffNode == nil || *saved.BootstrapSizeCliffNode != (bootstrapSizeCliffNode{Version: "pre-35419-old", Instance: "inst-old-1"}) {
			t.Fatalf("carried BootstrapSizeCliffNode = %+v, want {pre-35419-old inst-old-1}", saved.BootstrapSizeCliffNode)
		}

		// Pause a queued record under partialInfo: cliff node must still remain {pre-35419-old, inst-old-1}.
		queued := nodeDeployRecord{
			Target:           "hub-v2",
			State:            "queued",
			Phase:            "waiting_idle",
			At:               time.Now().UTC(),
			Auto:             true,
			From:             partialInfo.Version,
			PreviousInstance: partialInfo.Instance.ID,
		}
		queued.setBootstrapSizeCliff(bootstrapSizeCliffNode{Version: "pre-35419-old", Instance: "inst-old-1"}, nodeupdate.LegacyMaxSize)
		if err := d.opts.Store.PutSetting(context.Background(), m.deployRecordKey(), queued); err != nil {
			t.Fatal(err)
		}
		if !m.pauseQueuedSizeCliffRecord(context.Background(), m.peer, partialInfo, queued, nodeupdate.LegacyMaxSize, nodeupdate.LegacyMaxSize+4096) {
			t.Fatal("pauseQueuedSizeCliffRecord = false, want true")
		}
		var pausedRec nodeDeployRecord
		if found, err := d.opts.Store.Setting(context.Background(), m.deployRecordKey(), &pausedRec); err != nil || !found {
			t.Fatalf("load paused record: found=%v err=%v", found, err)
		}
		if pausedRec.BootstrapSizeCliffNode == nil || *pausedRec.BootstrapSizeCliffNode != (bootstrapSizeCliffNode{Version: "pre-35419-old", Instance: "inst-old-1"}) {
			t.Fatalf("paused BootstrapSizeCliffNode = %+v, want {pre-35419-old inst-old-1}", pausedRec.BootstrapSizeCliffNode)
		}
	})
}
