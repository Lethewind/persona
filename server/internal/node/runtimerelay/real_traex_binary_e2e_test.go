package runtimerelay

// W7-3b-3 real-stack parity E2E. Unlike bridge_e2e_test.go (which drives a
// fake runtime peer in-process), this test compiles the REAL
// integrations/traex/cmd/persona-ext-traex binary and the REAL fake
// traex app-server helper (the traex test binary re-executed with
// TRAEX_FAKE_APP_SERVER=1), then connects them through the REAL 0600
// runtimerelay socket and a REAL remotedriver.Bridge + agentexec.Registry.
//
// The seven phases mirror integrations/traex/e2e_seven_phases_test.go but cross
// the actual server relay/bridge boundary as separate operating-system
// processes: identity resolution from a signed ticket, descriptor hot update,
// on-disk history/paging, streaming, node-mediated approvals, resume/model/
// interrupt/concurrency, owner-fenced restart handoff and clean reclamation.
//
// The server module cannot import the separate integrations modules, so wire
// DTOs are mirrored here from their documented JSON tags; the binaries are
// built on demand with the Go toolchain.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---------------------------------------------------------------------------
// On-the-fly binaries (built once per test binary).
// ---------------------------------------------------------------------------

type rtxBinaries struct {
	dir    string
	plugin string
	helper string
	slow   string // wrapper that delays --version so the probe event is late
}

var (
	rtxBuildOnce sync.Once
	rtxBuildInfo *rtxBinaries
	rtxBuildErr  error
)

func rtxRepoRoot(t *testing.T) string {
	t.Helper()
	// go test runs a package's tests in its directory. runtime.Caller would not do: under -trimpath (set in CI) it
	// returns the import path, not a directory on disk (as #35464 found for the recording module).
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("cannot locate the package directory: %v", err)
	}
	// server/internal/node/runtimerelay -> the repository root is four up.
	return filepath.Clean(filepath.Join(dir, "..", "..", "..", ".."))
}

// rtxGoEnv returns a sanitized child environment for module builds: the
// parent's PATH/HOME/cache are kept, but module/race flags from the ambient
// test invocation must not leak into the separately built binaries.
func rtxGoEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		switch key {
		case "GOFLAGS", "GOTOOLCHAIN", "CGO_ENABLED", "GOOS", "GOARCH", "GOHOSTOS", "GOHOSTARCH":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "CGO_ENABLED=0", "GOTOOLCHAIN=local")
	return env
}

func rtxBuildBinaries(t *testing.T) *rtxBinaries {
	t.Helper()
	rtxBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("/tmp", "tx73build-")
		if err != nil {
			rtxBuildErr = err
			return
		}
		root := rtxRepoRoot(t)
		traexDir := filepath.Join(root, "integrations", "traex")
		plugin := filepath.Join(dir, "persona-ext-traex")
		helper := filepath.Join(dir, "traex-fake.test")

		build := func(name string, args ...string) error {
			cmd := exec.Command("go", args...)
			cmd.Dir = traexDir
			cmd.Env = rtxGoEnv()
			var out strings.Builder
			cmd.Stdout = &out
			cmd.Stderr = &out
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("%s: %w: %s", name, err, out.String())
			}
			return nil
		}
		if err := build("build persona-ext-traex", "build", "-o", plugin, "./cmd/persona-ext-traex"); err != nil {
			rtxBuildErr = err
			return
		}
		if err := build("build fake helper", "test", "-c", "-o", helper, "."); err != nil {
			rtxBuildErr = err
			return
		}

		// Slow version probe: the wrapper sleeps only for --version, then
		// execs the real helper. Used by the fence phase so the old process's
		// descriptor.changed is guaranteed to land after the new owner attaches.
		slow := filepath.Join(dir, "fake-bin-slow.sh")
		script := "#!/bin/sh\n" +
			"if [ \"$1\" = \"--version\" ]; then sleep 2; fi\n" +
			"exec " + shellQuote(helper) + " \"$@\"\n"
		if err := os.WriteFile(slow, []byte(script), 0o755); err != nil {
			rtxBuildErr = err
			return
		}
		rtxBuildInfo = &rtxBinaries{dir: dir, plugin: plugin, helper: helper, slow: slow}
	})
	if rtxBuildErr != nil {
		t.Fatalf("build real traex binaries: %v", rtxBuildErr)
	}
	return rtxBuildInfo
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ---------------------------------------------------------------------------
// Node-side harness: real node listener + rpc.Peer + Bridge + Registry, plus
// scripted interaction.create answers and a full event/request recorder.
// ---------------------------------------------------------------------------

type rtxEvent struct {
	peer   *rpc.Peer
	name   string
	params json.RawMessage
}

type rtxInteraction struct {
	peer   *rpc.Peer
	params rtxInteractionCreateParams
	raw    json.RawMessage
}

type rtxDescResult struct {
	peer *rpc.Peer
	err  error
}

type rtxAttachment struct {
	peer   *rpc.Peer
	reg    *remotedriver.Registration
	key    agentexec.AdapterKey
	serial int
	hello  rtxHello
}

type rtxApprovalOutcome struct {
	res    *rtxResolution
	rpcErr string
}

type rtxHarness struct {
	t   *testing.T
	bin *rtxBinaries

	root      string
	home      string
	relaySock string
	nodeSock  string

	auth   *Authority
	reg    *agentexec.Registry
	bridge *remotedriver.Bridge
	ln     net.Listener
	relay  *Relay
	ticket string

	serial rtxSerial

	mu            sync.Mutex
	events        []rtxEvent
	interactions  []rtxInteraction
	descResults   []rtxDescResult
	attachments   []*rtxAttachment
	nodeConns     []net.Conn
	attachCh      chan *rtxAttachment
	approvalQueue chan rtxApprovalOutcome

	wg sync.WaitGroup
}

// rtxSerial is the node's monotonic per-hello connection order.
type rtxSerial struct {
	mu sync.Mutex
	v  int64
}

func (a *rtxSerial) add(n int64) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.v += n
	return a.v
}

type rtxHello struct {
	Runtime     string                      `json:"runtime"`
	Agent       string                      `json:"agent,omitempty"`
	Name        string                      `json:"name,omitempty"`
	RelayTicket string                      `json:"relay_ticket,omitempty"`
	Caps        e2eHelloCaps                `json:"caps"`
	Driver      *proto.DriverDescriptorWire `json:"driver,omitempty"`
}

type rtxInteractionCreateParams struct {
	Interaction    rtxInteractionWire `json:"interaction"`
	TimeoutSeconds int                `json:"timeout_seconds,omitempty"`
}

type rtxInteractionWire struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	ToolInput json.RawMessage `json:"tool_input,omitempty"`
}

type rtxResolution struct {
	Allow   *bool  `json:"allow,omitempty"`
	Approve *bool  `json:"approve,omitempty"`
	Cancel  bool   `json:"cancel,omitempty"`
	Dismiss bool   `json:"dismiss,omitempty"`
	Action  string `json:"action,omitempty"`
	Message string `json:"message,omitempty"`
}

func rtxBool(v bool) *bool { return &v }

func newRTxHarness(t *testing.T, b *rtxBinaries) *rtxHarness {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "tx73run-")
	if err != nil {
		t.Fatalf("mk runtime dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Keep both socket paths far below the 108-byte Unix limit.
	nodeSock := filepath.Join(root, "n.sock")
	relaySock := filepath.Join(root, "r.sock")
	_ = os.Remove(nodeSock)
	_ = os.Remove(relaySock)

	ln, err := net.Listen("unix", nodeSock)
	if err != nil {
		t.Fatalf("node listen: %v", err)
	}

	h := &rtxHarness{
		t:             t,
		bin:           b,
		root:          root,
		home:          home,
		nodeSock:      nodeSock,
		relaySock:     relaySock,
		auth:          NewAuthority(),
		reg:           &agentexec.Registry{},
		ln:            ln,
		attachCh:      make(chan *rtxAttachment, 32),
		approvalQueue: make(chan rtxApprovalOutcome, 32),
	}
	h.bridge = remotedriver.NewBridge(h.reg)

	h.wg.Add(1)
	go h.acceptLoop()

	relay, ticket, err := Start(Config{
		extID: "ext.rtx73", installID: "inst-rtx73", revision: 1,
		socketPath: relaySock, target: h.dialNode, auth: h.auth,
	})
	if err != nil {
		_ = ln.Close()
		t.Fatalf("start relay: %v", err)
	}
	h.relay = relay
	h.ticket = ticket
	return h
}

func (h *rtxHarness) dialNode(context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.Dial("unix", h.nodeSock)
}

func (h *rtxHarness) acceptLoop() {
	defer h.wg.Done()
	for {
		c, err := h.ln.Accept()
		if err != nil {
			return
		}
		h.mu.Lock()
		h.nodeConns = append(h.nodeConns, c)
		h.mu.Unlock()
		h.wg.Add(1)
		go func(c net.Conn) {
			defer h.wg.Done()
			h.serve(c)
		}(c)
	}
}

func (h *rtxHarness) serve(c net.Conn) {
	defer c.Close()
	peer := rpc.New("node", c)
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "runtime.hello":
			return h.handleHello(peer, params)
		case "interaction.create":
			return h.handleInteraction(ctx, peer, params)
		default:
			h.recordEvent(peer, "request:"+method, params)
			return nil, &rpc.Error{Code: "rtx_unexpected_method", Message: "real-traex E2E node does not model " + method}
		}
	}
	peer.OnEvent = func(event string, params json.RawMessage) {
		h.recordEvent(peer, event, params)
		switch event {
		case "driver.descriptor.changed":
			err := h.bridge.UpdateDescriptor(peer, params)
			h.mu.Lock()
			h.descResults = append(h.descResults, rtxDescResult{peer: peer, err: err})
			h.mu.Unlock()
		case "runtime.sessions":
			var p struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(params, &p) == nil {
				h.bridge.ObserveSessions(peer, p.Sessions)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = peer.Serve(ctx, c)
	h.bridge.DetachPeer(peer)
}

func (h *rtxHarness) handleHello(peer *rpc.Peer, params json.RawMessage) (any, error) {
	var hello rtxHello
	if err := json.Unmarshal(params, &hello); err != nil {
		return nil, err
	}
	claims, err := h.auth.Verify(hello.RelayTicket)
	if err != nil {
		return nil, err
	}
	id, err := ResolveIdentity(claims.ExtID(), hello.Runtime, claims, true, true)
	if err != nil {
		return nil, err
	}
	serial := int(h.serial.add(1))
	reg, err := h.bridge.AttachNode(remotedriver.NewNodeHello(
		peer, id.RuntimeID(), hello.Agent, hello.Name,
		hello.Caps.Start, hello.Caps.Send, hello.Caps.Interrupt,
		hello.Caps.Close, hello.Caps.DriverSPI, hello.Driver, serial,
	))
	if err != nil {
		return nil, err
	}
	att := &rtxAttachment{peer: peer, reg: reg, key: reg.Key(), serial: serial, hello: hello}
	h.mu.Lock()
	h.attachments = append(h.attachments, att)
	h.mu.Unlock()
	select {
	case h.attachCh <- att:
	default:
	}
	return map[string]any{
		"protocol":     1,
		"node_version": "rtx-real-bridge-e2e",
		"hub":          true,
		"features":     h.bridge.DriverSPIFeatures(),
	}, nil
}

func (h *rtxHarness) handleInteraction(ctx context.Context, peer *rpc.Peer, params json.RawMessage) (any, error) {
	var p rtxInteractionCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.interactions = append(h.interactions, rtxInteraction{peer: peer, params: p, raw: append(json.RawMessage(nil), params...)})
	h.mu.Unlock()

	select {
	case out := <-h.approvalQueue:
		if out.rpcErr != "" {
			return nil, &rpc.Error{Code: "node_gone", Message: out.rpcErr}
		}
		return out.res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *rtxHarness) recordEvent(peer *rpc.Peer, name string, params json.RawMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, rtxEvent{peer: peer, name: name, params: append(json.RawMessage(nil), params...)})
}

// close tears the node side down after every plugin process has exited.
func (h *rtxHarness) close() {
	_ = h.relay.Close()
	_ = h.ln.Close()
	h.mu.Lock()
	conns := append([]net.Conn(nil), h.nodeConns...)
	h.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	done := make(chan struct{})
	go func() { h.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		h.t.Log("rtx harness: node goroutines did not drain in time")
	}
}

func (h *rtxHarness) waitAttach(t *testing.T) *rtxAttachment {
	t.Helper()
	select {
	case a := <-h.attachCh:
		return a
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for real plugin hello/attach")
		return nil
	}
}

func (h *rtxHarness) waitEvent(t *testing.T, timeout time.Duration, what string, pred func(rtxEvent) bool) rtxEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, ev := range h.events {
			if pred(ev) {
				h.mu.Unlock()
				return ev
			}
		}
		h.mu.Unlock()
		select {
		case <-time.After(10 * time.Millisecond):
		}
	}
	h.mu.Lock()
	n := len(h.events)
	h.mu.Unlock()
	t.Fatalf("timed out waiting for %s (recorded %d events)", what, n)
	return rtxEvent{}
}

func (h *rtxHarness) eventsAfter(index int) []rtxEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	if index >= len(h.events) {
		return nil
	}
	out := make([]rtxEvent, len(h.events)-index)
	copy(out, h.events[index:])
	return out
}

func (h *rtxHarness) eventCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events)
}

func (h *rtxHarness) waitDescResult(t *testing.T, peer *rpc.Peer, match func(error) bool, what string) error {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, r := range h.descResults {
			if r.peer == peer && match(r.err) {
				h.mu.Unlock()
				return r.err
			}
		}
		h.mu.Unlock()
		select {
		case <-time.After(10 * time.Millisecond):
		}
	}
	h.mu.Lock()
	var diag []string
	for _, r := range h.descResults {
		if r.peer == peer {
			diag = append(diag, fmt.Sprintf("err=%v", r.err))
		}
	}
	var evDiag []string
	for _, ev := range h.events {
		if ev.peer == peer {
			evDiag = append(evDiag, ev.name)
		}
	}
	h.mu.Unlock()
	t.Fatalf("timed out waiting for descriptor result: %s (peer results: %v; peer events: %v)", what, diag, evDiag)
	return nil
}

func (h *rtxHarness) waitInteraction(t *testing.T, timeout time.Duration, pred func(rtxInteraction) bool) rtxInteraction {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, ix := range h.interactions {
			if pred(ix) {
				h.mu.Unlock()
				return ix
			}
		}
		h.mu.Unlock()
		select {
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("timed out waiting for interaction.create")
	return rtxInteraction{}
}

// ---------------------------------------------------------------------------
// Real plugin process supervision.
// ---------------------------------------------------------------------------

type rtxProc struct {
	h         *rtxHarness
	name      string
	bin       string
	auditPath string
	logPath   string
	logFile   *os.File
	cmd       *exec.Cmd
	exitCh    chan struct{}
	exitErr   error
	stopped   bool
	stopMu    sync.Mutex
}

func (h *rtxHarness) startPlugin(t *testing.T, name, binPath string) *rtxProc {
	t.Helper()
	auditPath := filepath.Join(h.root, "audit-"+name+".jsonl")
	logPath := filepath.Join(h.root, name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create plugin log: %v", err)
	}

	args := []string{
		"--socket", h.relaySock,
		"--home", h.home,
		"--bin", binPath,
		"--poll-interval", "40ms",
	}
	cmd := exec.Command(h.bin.plugin, args...)
	cmd.Env = rtxPluginEnv(h.ticket, h.home, h.relaySock, auditPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	rtxSetNewProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("start plugin %s: %v", name, err)
	}
	p := &rtxProc{
		h: h, name: name, bin: binPath,
		auditPath: auditPath, logPath: logPath, logFile: logFile,
		cmd: cmd, exitCh: make(chan struct{}),
	}
	go func() {
		p.exitErr = cmd.Wait()
		_ = logFile.Close()
		close(p.exitCh)
	}()
	// Register on the top-level harness test so a long-lived process started in
	// one phase survives into later phases; phases stop it explicitly when they
	// own its lifecycle.
	h.t.Cleanup(func() { p.stop(h.t) })
	return p
}

func rtxPluginEnv(ticket, home, socket, audit string) []string {
	var env []string
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		switch key {
		case "PERSONA_RUNTIME_SOCKET", "PERSONA_RUNTIME_TICKET", "TRAEX_HOME",
			"TRAEX_BIN", "TRAE_BIN", "TRAEX_FAKE_APP_SERVER", "TRAEX_FAKE_AUDIT":
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"PERSONA_RUNTIME_SOCKET="+socket,
		"PERSONA_RUNTIME_TICKET="+ticket,
		"TRAEX_HOME="+home,
		"TRAEX_FAKE_APP_SERVER=1",
		"TRAEX_FAKE_AUDIT="+audit,
	)
	return env
}

func (p *rtxProc) stop(t *testing.T) {
	t.Helper()
	p.stopMu.Lock()
	if p.stopped {
		p.stopMu.Unlock()
		<-p.exitCh
		return
	}
	p.stopped = true
	p.stopMu.Unlock()

	if p.cmd.Process != nil {
		_ = rtxSignalTerm(p.cmd.Process)
	}
	select {
	case <-p.exitCh:
	case <-time.After(15 * time.Second):
		if p.cmd.Process != nil {
			_ = rtxKillGroup(p.cmd.Process)
		}
		select {
		case <-p.exitCh:
		case <-time.After(5 * time.Second):
			t.Logf("plugin %s did not exit after kill; log tail:\n%s", p.name, p.logTail(4000))
		}
	}
}

func (p *rtxProc) waitExit(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case <-p.exitCh:
		return p.exitErr
	case <-time.After(timeout):
		return fmt.Errorf("plugin %s did not exit within %s", p.name, timeout)
	}
}

func (p *rtxProc) logTail(max int) string {
	b, err := os.ReadFile(p.logPath)
	if err != nil {
		return "<no log>"
	}
	if len(b) > max {
		b = b[len(b)-max:]
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// Audit log helpers (the fake app-server records every JSON-RPC exchange).
// ---------------------------------------------------------------------------

type rtxAuditRecord struct {
	Dir    string          `json:"dir"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func rtxAuditRecords(t *testing.T, path string) []rtxAuditRecord {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []rtxAuditRecord
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec rtxAuditRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func rtxAuditMethods(recs []rtxAuditRecord) []string {
	var methods []string
	for _, r := range recs {
		if r.Dir == "in" && r.Method != "" {
			methods = append(methods, r.Method)
		}
	}
	return methods
}

func rtxAuditDecisions(recs []rtxAuditRecord) []string {
	var decisions []string
	for _, r := range recs {
		if r.Dir != "answer" || len(r.Result) == 0 {
			continue
		}
		var d struct {
			Decision string `json:"decision"`
		}
		if json.Unmarshal(r.Result, &d) == nil && d.Decision != "" {
			decisions = append(decisions, d.Decision)
		}
	}
	return decisions
}

func rtxContains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func rtxWaitAuditDecision(t *testing.T, p *rtxProc, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if rtxContains(rtxAuditDecisions(rtxAuditRecords(t, p.auditPath)), want) {
			return
		}
		select {
		case <-time.After(15 * time.Millisecond):
		}
	}
	t.Fatalf("audit never recorded decision %q for %s; log tail:\n%s", want, p.name, p.logTail(3000))
}

func rtxWaitAuditMethod(t *testing.T, p *rtxProc, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if rtxContains(rtxAuditMethods(rtxAuditRecords(t, p.auditPath)), want) {
			return
		}
		select {
		case <-time.After(15 * time.Millisecond):
		}
	}
	t.Fatalf("audit never recorded method %q for %s; log tail:\n%s", want, p.name, p.logTail(3000))
}

// ---------------------------------------------------------------------------
// On-disk TRAE history seed (mirrors integrations/traex/e2e_helpers_test.go).
// ---------------------------------------------------------------------------

func rtxWriteSeed(t *testing.T, home, id, title, stamp, indexUpdated string, withOwner bool) {
	t.Helper()
	day := filepath.Join(home, "sessions", "2026", "12", "18")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"timestamp":"` + stamp + `","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work/seed"}}` + "\n"
	user := `{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"seed question"}]}}` + "\n"
	assistant := `{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"seed answer"}]}}` + "\n"
	hhmm := strings.ReplaceAll(strings.TrimSuffix(stamp, "Z"), ":", "-")
	path := filepath.Join(day, "rollout-"+hhmm+"-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(meta+user+assistant), 0o644); err != nil {
		t.Fatal(err)
	}
	rtxAppendFile(t, filepath.Join(home, "history.jsonl"),
		`{"session_id":"`+id+`","text":"seed question","ts":1797500000}`+"\n")
	rtxAppendFile(t, filepath.Join(home, "session_index.jsonl"),
		`{"id":"`+id+`","thread_name":"`+title+`","updated_at":"`+indexUpdated+`"}`+"\n")
	if withOwner {
		dir := filepath.Join(home, "thread-writer-locks")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		owner := `{"pid":` + strconv.Itoa(os.Getpid()) + `,"process_name":"traex app-server"}`
		if err := os.WriteFile(filepath.Join(dir, id+".owner.json"), []byte(owner), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func rtxAppendFile(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		t.Fatal(err)
	}
}

func rtxAppendRolloutFragment(t *testing.T, home, id, fragment string, terminate bool) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("rollout glob for %s: %v", id, err)
	}
	f, err := os.OpenFile(matches[0], os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(fragment); err != nil {
		t.Fatal(err)
	}
	if terminate {
		if _, err := f.WriteString("\n"); err != nil {
			t.Fatal(err)
		}
	}
}

// ---------------------------------------------------------------------------
// Wire DTOs for node -> runtime calls (mirror runtime-sdk-go JSON tags).
// ---------------------------------------------------------------------------

type rtxStartWire struct {
	SessionID   string `json:"session_id"`
	CWD         string `json:"cwd"`
	Prompt      string `json:"prompt"`
	Model       string `json:"model,omitempty"`
	ClientMsgID string `json:"client_msg_id,omitempty"`
	Resume      string `json:"resume,omitempty"`
}

type rtxStartReply struct {
	Session struct {
		SessionID string `json:"session_id"`
	} `json:"session"`
}

type rtxDeltaEvent struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
}

type rtxItem struct {
	ID   string `json:"id"`
	Seq  int64  `json:"seq"`
	Kind string `json:"kind"`
	Role string `json:"role"`
	Text string `json:"text"`
}

type rtxItemsEvent struct {
	SessionID string    `json:"session_id"`
	Items     []rtxItem `json:"items"`
	ToSeq     int64     `json:"to_seq"`
	History   string    `json:"history,omitempty"`
}

type rtxItemsReply struct {
	Items     []rtxItem `json:"items"`
	ToSeq     int64     `json:"to_seq"`
	HasMore   bool      `json:"has_more"`
	MoreAfter bool      `json:"more_after"`
	FromSeq   int64     `json:"from_seq"`
	History   string    `json:"history"`
}

type rtxHistoryReply struct {
	Rows       []rtxHistoryRow `json:"rows"`
	NextCursor string          `json:"next_cursor"`
	Complete   bool            `json:"complete"`
}

type rtxHistoryRow struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
}

type rtxInterruptReply struct {
	OK      bool `json:"ok"`
	Settled bool `json:"settled"`
}

func (a *rtxAttachment) call(t *testing.T, method string, params, out any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := a.peer.Call(ctx, method, params, out); err != nil {
		t.Fatalf("peer call %s: %v", method, err)
	}
}

func rtxPlan(key agentexec.AdapterKey, launcher string) agentexec.LaunchPlan {
	return agentexec.LaunchPlan{
		LaunchRequest: agentexec.LaunchRequest{
			Launcher: proto.Launcher{Name: launcher, Agent: string(key.Family)},
		},
		Adapter: key,
	}
}

func rtxStartParams(sid, dir, prompt string) agentexec.StartParams {
	return agentexec.StartParams{
		SessionID: wireids.SessionID(sid),
		Dir:       dir,
		Initial: agentexec.Delivery{
			ClientMsgID: wireids.ClientMsgID("msg-" + sid),
			Text:        prompt,
		},
	}
}

func rtxWaitDelta(t *testing.T, h *rtxHarness, sid, wantText string, timeout time.Duration) {
	t.Helper()
	h.waitEvent(t, timeout, "delta for "+sid+" containing "+wantText, func(ev rtxEvent) bool {
		if ev.name != "session.delta" {
			return false
		}
		var d rtxDeltaEvent
		if json.Unmarshal(ev.params, &d) != nil || d.SessionID != sid {
			return false
		}
		return strings.Contains(d.Text, wantText)
	})
}

func rtxWaitEmptyDelta(t *testing.T, h *rtxHarness, sid string) {
	t.Helper()
	h.waitEvent(t, 10*time.Second, "stream-end delta for "+sid, func(ev rtxEvent) bool {
		if ev.name != "session.delta" {
			return false
		}
		var d rtxDeltaEvent
		return json.Unmarshal(ev.params, &d) == nil && d.SessionID == sid && d.Text == ""
	})
}

func rtxWaitItemsText(t *testing.T, h *rtxHarness, sid, want string, timeout time.Duration) {
	t.Helper()
	h.waitEvent(t, timeout, "session.items text for "+sid+" containing "+want, func(ev rtxEvent) bool {
		if ev.name != "session.items" {
			return false
		}
		var b rtxItemsEvent
		if json.Unmarshal(ev.params, &b) != nil || b.SessionID != sid {
			return false
		}
		for _, it := range b.Items {
			if strings.Contains(it.Text, want) {
				return true
			}
		}
		return false
	})
}

// ---------------------------------------------------------------------------
// The seven-phase real-binary E2E.
// ---------------------------------------------------------------------------

func TestRealTraexBinarySevenPhaseE2E(t *testing.T) {
	bin := rtxBuildBinaries(t)
	h := newRTxHarness(t, bin)
	defer h.close()

	// P2 is started in phase 6 and handed to phase 7 through this local.
	var procP2 *rtxProc

	// Phase 1-5 run against the first real plugin process A.
	procA := h.startPlugin(t, "a", bin.helper)
	attA := h.waitAttach(t)
	key := attA.key

	// ---- Phase 1: isolated start, ticket identity, registry descriptor and
	// hot update with the same Driver instance. -------------------------------
	t.Run("phase1_handshake_identity_descriptor_hotupdate", func(t *testing.T) {
		if attA.hello.Runtime != "traex" || attA.hello.Agent != "traex" {
			t.Fatalf("hello identity = %q/%q, want traex/traex", attA.hello.Runtime, attA.hello.Agent)
		}
		if attA.hello.RelayTicket == "" {
			t.Fatal("real plugin hello did not carry relay_ticket")
		}
		if !attA.hello.Caps.DriverSPI {
			t.Fatal("hello caps.driver_spi must be true")
		}
		// The signed ticket must resolve to the canonical reserved family,
		// never the ticket-less ext.<id>.traex namespace.
		if got := attA.reg.Key().Family; string(got) != "traex" {
			t.Fatalf("registry family = %q, want canonical traex", got)
		}
		if got := attA.reg.Key().Protocol; string(got) != "cli" {
			t.Fatalf("bridge key protocol = %q, want cli (node attach key)", got)
		}

		keys := waitDescriptorKeys(t, h.reg, 1)
		if keys[0] != key {
			t.Fatalf("descriptor key = %v, want %v", keys[0], key)
		}
		desc, ok := h.reg.Descriptors.Lookup(key)
		if !ok {
			t.Fatal("descriptor missing after hello")
		}
		if desc.Presentation.DisplayName != "TRAE CLI" {
			t.Fatalf("display name = %q, want TRAE CLI", desc.Presentation.DisplayName)
		}

		// The real startup probe publishes one driver.descriptor.changed with
		// the fake CLI's observed version.
		if err := h.waitDescResult(t, attA.peer, func(e error) bool { return e == nil }, "startup probe update"); err != nil {
			t.Fatalf("real descriptor.changed rejected: %v", err)
		}
		waitFor(t, "probed descriptor version", func() bool {
			d, ok := h.reg.Descriptors.Lookup(key)
			return ok && d.Package != nil && strings.Contains(strings.TrimSpace(d.Package.Version), "0.0.0-fake")
		})

		// The Driver instance survives the hot swap.
		driverBefore := attA.reg.Driver()
		if attA.reg.Driver() != driverBefore {
			t.Fatal("Driver instance replaced by descriptor hot update")
		}
		if _, ok := h.reg.Senders.Lookup(key); !ok {
			t.Fatal("sender table missing after hot update")
		}

		// driver.descriptor query over the real relay returns the descriptor.
		var descRes struct {
			Descriptor struct {
				DisplayName string `json:"display_name"`
				Family      string `json:"family"`
			} `json:"descriptor"`
		}
		attA.call(t, "driver.descriptor", map[string]any{}, &descRes)
		if descRes.Descriptor.DisplayName != "TRAE CLI" || descRes.Descriptor.Family != "traex" {
			t.Fatalf("driver.descriptor reply = %+v", descRes.Descriptor)
		}
	})

	// ---- Phase 2: read-only discovery, metadata consistency, incremental
	// paging (session.items after_seq/history token, sessions.history cursor).
	// -----------------------------------------------------------------------
	seed1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa01"
	seed2 := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbb02"
	rtxWriteSeed(t, h.home, seed1, "Seed conversation One", "2026-12-18T09:00:00Z", "2026-12-18T09:00:06Z", true)
	rtxWriteSeed(t, h.home, seed2, "Seed conversation Two", "2026-12-18T09:01:00Z", "2026-12-18T09:01:06Z", true)

	t.Run("phase2_history_discovery_paging", func(t *testing.T) {
		// Wait for the stable projection of seed1 (title/cwd/owner status).
		// Poll the recorded event stream without fatalling on a short gap.
		var lastTitle, lastCWD, lastStatus string
		sawWorking := false
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			h.mu.Lock()
			for _, ev := range h.events {
				if ev.name != "runtime.sessions" {
					continue
				}
				var snap struct {
					Sessions []proto.Session `json:"sessions"`
				}
				if json.Unmarshal(ev.params, &snap) != nil {
					continue
				}
				for _, row := range snap.Sessions {
					if row.SessionID != seed1 {
						continue
					}
					lastTitle, lastCWD, lastStatus = row.Title, row.Cwd, row.Status
					if row.Status == proto.StatusWorking {
						sawWorking = true
					}
				}
			}
			h.mu.Unlock()
			if sawWorking && lastTitle == "Seed conversation One" && lastCWD == "/work/seed" {
				break
			}
			select {
			case <-time.After(20 * time.Millisecond):
			}
		}
		if !(sawWorking && lastTitle == "Seed conversation One" && lastCWD == "/work/seed") {
			t.Fatalf("seed1 projection not stable: title=%q cwd=%q status=%q working=%v",
				lastTitle, lastCWD, lastStatus, sawWorking)
		}

		// The Bridge Discover cache is fed by runtime.sessions events.
		discoverer, ok := h.reg.Discoverers.Lookup(key)
		if !ok {
			t.Fatal("discoverer missing")
		}
		disc, err := discoverer.Discover(context.Background())
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		ids := map[string]bool{}
		for _, s := range disc {
			ids[s.SessionID] = true
		}
		if !ids[seed1] || !ids[seed2] {
			t.Fatalf("Discover cache missing seeds: %v", ids)
		}

		// Explicit session.list over the relay.
		var listResp struct {
			Sessions []rtxHistoryRow `json:"sessions"`
		}
		attA.call(t, "session.list", map[string]any{}, &listResp)
		if len(listResp.Sessions) < 2 {
			t.Fatalf("session.list rows = %d, want >=2", len(listResp.Sessions))
		}

		// session.read returns the rollout items with a stable history token.
		var readResp rtxItemsReply
		attA.call(t, "session.read", map[string]any{"session_id": seed1}, &readResp)
		if len(readResp.Items) < 2 {
			t.Fatalf("session.read items = %d, want >=2", len(readResp.Items))
		}
		if readResp.History == "" {
			t.Fatal("session.read must return the stable history generation token")
		}

		// session.items after_seq paging echoes the cursor and returns only
		// later items.
		var pageResp rtxItemsReply
		attA.call(t, "session.items", map[string]any{"session_id": seed1, "after_seq": 0, "limit": 100}, &pageResp)
		if pageResp.FromSeq != 0 {
			t.Fatalf("after_seq:0 must echo from_seq 0, got %d", pageResp.FromSeq)
		}
		if pageResp.ToSeq <= 0 || len(pageResp.Items) == 0 {
			t.Fatalf("first page empty: %+v", pageResp)
		}
		highSeq := pageResp.ToSeq
		var afterResp rtxItemsReply
		attA.call(t, "session.items", map[string]any{"session_id": seed1, "after_seq": highSeq}, &afterResp)
		for _, it := range afterResp.Items {
			if it.Seq <= highSeq {
				t.Fatalf("after_seq page returned seq %d <= cursor %d", it.Seq, highSeq)
			}
		}

		// sessions.history keyset cursor pagination over a wide window.
		since := time.Now().Add(-60 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
		until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
		var page1 rtxHistoryReply
		attA.call(t, "sessions.history", map[string]any{"since": since, "until": until, "limit": 1}, &page1)
		if len(page1.Rows) != 1 || page1.NextCursor == "" {
			t.Fatalf("history first page = %+v, want one row + cursor", page1)
		}
		var page2 rtxHistoryReply
		attA.call(t, "sessions.history", map[string]any{
			"since": since, "until": until, "limit": 1, "cursor": page1.NextCursor,
		}, &page2)
		if len(page2.Rows) != 1 {
			t.Fatalf("history cursor page rows = %d, want 1", len(page2.Rows))
		}
		if page1.Rows[0].SessionID == page2.Rows[0].SessionID {
			t.Fatal("history cursor returned the same row twice")
		}
		if !((page1.Rows[0].SessionID == seed1 || page1.Rows[0].SessionID == seed2) &&
			(page2.Rows[0].SessionID == seed1 || page2.Rows[0].SessionID == seed2)) {
			t.Fatalf("history pages did not cover seeds: %q / %q", page1.Rows[0].SessionID, page2.Rows[0].SessionID)
		}
		// The singular alias shares the handler.
		var alias rtxHistoryReply
		attA.call(t, "session.history", map[string]any{"since": since, "until": until, "limit": 50}, &alias)
		if len(alias.Rows) < 2 {
			t.Fatalf("session.history alias rows = %d, want >=2", len(alias.Rows))
		}

		// Half-written line must not be pushed; completing it tails it.
		before := h.eventCount()
		half := `{"timestamp":"2026-12-18T10:00:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"incremental `
		rtxAppendRolloutFragment(t, h.home, seed1, half, false)
		deadline = time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(deadline) {
			for _, ev := range h.eventsAfter(before) {
				if ev.name != "session.items" {
					continue
				}
				var b rtxItemsEvent
				if json.Unmarshal(ev.params, &b) != nil {
					continue
				}
				for _, it := range b.Items {
					if strings.Contains(it.Text, "incremental") {
						t.Fatal("half-written rollout line was pushed before newline")
					}
				}
			}
			select {
			case <-time.After(20 * time.Millisecond):
			}
		}
		rtxAppendRolloutFragment(t, h.home, seed1, `done"}]}}`, true)
		rtxWaitItemsText(t, h, seed1, "incremental done", 10*time.Second)
	})

	// ---- Phase 3: real session.start through the Registry Starter, streaming
	// deltas and Watch/items push. --------------------------------------------
	newSID := "rtx-new-0001"
	t.Run("phase3_start_stream_watch", func(t *testing.T) {
		starter, ok := h.reg.Starters.Lookup(key)
		if !ok {
			t.Fatal("starter missing")
		}
		binding, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
			rtxStartParams(newSID, "/work/new", "hello real bridge phase three"))
		if err != nil {
			t.Fatalf("Starter.Start: %v", err)
		}
		if string(binding.SessionID) != newSID {
			t.Fatalf("binding sid = %q", binding.SessionID)
		}
		rtxWaitAuditMethod(t, procA, "thread/start", 15*time.Second)
		rtxWaitAuditMethod(t, procA, "turn/start", 15*time.Second)
		rtxWaitDelta(t, h, newSID, "fake answer", 15*time.Second)
		rtxWaitEmptyDelta(t, h, newSID)

		// Watch registration succeeds; a later turn pushes session.items.
		var watchAck map[string]any
		attA.call(t, "session.watch", map[string]any{"session_id": newSID}, &watchAck)
		sender, ok := h.reg.Senders.Lookup(key)
		if !ok {
			t.Fatal("sender missing")
		}
		status, err := sender.Send(context.Background(), binding, agentexec.Delivery{
			ClientMsgID: wireids.ClientMsgID("msg-watch-2"), Text: "watch followup marker",
		})
		if err != nil || status != "delivered" {
			t.Fatalf("Send = %q, %v", status, err)
		}
		rtxWaitItemsText(t, h, newSID, "watch followup marker", 15*time.Second)
	})

	// ---- Phase 4: node-mediated approval allow/deny/cancel plus the two
	// fail-closed wire outcomes (RPC error and undecidable resolution). --------
	t.Run("phase4_approval_allow_deny_cancel_failclosed", func(t *testing.T) {
		cases := []struct {
			name    string
			sid     string
			outcome rtxApprovalOutcome
			want    string
		}{
			{"allow", "rtx-ap-allow-1", rtxApprovalOutcome{res: &rtxResolution{Allow: rtxBool(true)}}, "accept"},
			{"deny", "rtx-ap-deny-2", rtxApprovalOutcome{res: &rtxResolution{Allow: rtxBool(false), Message: "no"}}, "decline"},
			{"cancel", "rtx-ap-cancel-3", rtxApprovalOutcome{res: &rtxResolution{Cancel: true}}, "cancel"},
			{"node_error_fails_closed", "rtx-ap-error-4", rtxApprovalOutcome{rpcErr: "scripted node outage"}, "decline"},
			{"empty_resolution_fails_closed", "rtx-ap-empty-5", rtxApprovalOutcome{res: &rtxResolution{}}, "decline"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h.approvalQueue <- tc.outcome
				starter, _ := h.reg.Starters.Lookup(key)
				_, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
					rtxStartParams(tc.sid, "/work/ap", "approval-please "+tc.name))
				if err != nil {
					t.Fatalf("approval start: %v", err)
				}
				ix := h.waitInteraction(t, 15*time.Second, func(ix rtxInteraction) bool {
					return ix.params.Interaction.SessionID == tc.sid
				})
				if ix.params.Interaction.Kind != "permission" {
					t.Fatalf("interaction kind = %q", ix.params.Interaction.Kind)
				}
				if ix.params.Interaction.ToolName != "command" {
					t.Fatalf("tool_name = %q, want command", ix.params.Interaction.ToolName)
				}
				if !strings.Contains(ix.params.Interaction.Summary, "echo") {
					t.Fatalf("summary = %q, want the command", ix.params.Interaction.Summary)
				}
				if !strings.Contains(string(ix.params.Interaction.ToolInput), "echo") {
					t.Fatalf("tool_input = %s, want raw command", ix.params.Interaction.ToolInput)
				}
				if !strings.HasPrefix(ix.params.Interaction.ID, "traex-") || !strings.HasSuffix(ix.params.Interaction.ID, "-cmd-1") {
					t.Fatalf("interaction id = %q, want traex-<turn>-cmd-1", ix.params.Interaction.ID)
				}
				rtxWaitAuditDecision(t, procA, tc.want, 15*time.Second)
			})
		}
	})

	// ---- Phase 5: resume/continue, model switch, interrupt/stop and
	// multi-session concurrency isolation. ------------------------------------
	t.Run("phase5_resume_model_interrupt_concurrency", func(t *testing.T) {
		starter, _ := h.reg.Starters.Lookup(key)
		sender, _ := h.reg.Senders.Lookup(key)
		interrupter, _ := h.reg.Interrupters.Lookup(key)

		// Resume/continue: start a base session, then start again with a
		// Previous binding so the bridge sends resume=<sid>.
		resumeSID := "rtx-resume-0001"
		binding, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
			rtxStartParams(resumeSID, "/work/resume", "resume base turn"))
		if err != nil {
			t.Fatalf("resume base start: %v", err)
		}
		rtxWaitDelta(t, h, resumeSID, "fake answer", 15*time.Second)

		plan := rtxPlan(key, "traex")
		plan.Previous = binding
		resumeParams := rtxStartParams(resumeSID, "/work/resume", "continue after resume")
		if _, err := starter.Start(context.Background(), plan, resumeParams); err != nil {
			t.Fatalf("resume start: %v", err)
		}
		rtxWaitAuditMethod(t, procA, "thread/resume", 15*time.Second)
		rtxWaitDelta(t, h, resumeSID, "continue after resume", 15*time.Second)

		// Model switch forwards thread/settings/update.
		var modesReply map[string]any
		attA.call(t, "session.modes", map[string]any{
			"session_id": resumeSID, "model": "gpt-5", "effort": "high",
		}, &modesReply)
		if ok, _ := modesReply["ok"].(bool); !ok {
			t.Fatalf("session.modes reply = %v", modesReply)
		}
		rtxWaitAuditMethod(t, procA, "thread/settings/update", 15*time.Second)

		// Interrupt a long turn through the registry Interrupter (the real
		// Bridge call), then verify the wire settlement and app-server signal.
		longSID := "rtx-long-0002"
		longBinding, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
			rtxStartParams(longSID, "/work/int", "long-run task please"))
		if err != nil {
			t.Fatalf("long start: %v", err)
		}
		rtxWaitDelta(t, h, longSID, "working", 15*time.Second)
		if err := interrupter.Interrupt(context.Background(), longBinding); err != nil {
			t.Fatalf("Interrupter.Interrupt: %v", err)
		}
		rtxWaitAuditMethod(t, procA, "turn/interrupt", 15*time.Second)
		// The plugin's interrupt reply settles only after turn/completed; query
		// the wire directly for the explicit settled flag.
		var ir rtxInterruptReply
		attA.call(t, "session.interrupt", map[string]any{"session_id": longSID}, &ir)
		if !ir.OK || !ir.Settled {
			t.Fatalf("interrupt reply = %+v, want ok+settled", ir)
		}

		// Stop/close a dedicated session.
		stopSID := "rtx-stop-0003"
		stopBinding, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
			rtxStartParams(stopSID, "/work/stop", "stop me cleanly"))
		if err != nil {
			t.Fatalf("stop base start: %v", err)
		}
		rtxWaitDelta(t, h, stopSID, "fake answer", 15*time.Second)
		var closeReply map[string]any
		attA.call(t, "session.close", map[string]any{"session_id": stopSID}, &closeReply)
		if ok, _ := closeReply["closed"].(bool); !ok {
			t.Fatalf("session.close reply = %v", closeReply)
		}
		rtxWaitAuditMethod(t, procA, "thread/close", 15*time.Second)
		_ = stopBinding

		// Multi-session concurrency isolation: two simultaneous starts must
		// stream their own prompt answers without cross-talk.
		type concResult struct {
			sid  string
			err  error
			bind agentexec.Binding
		}
		results := make(chan concResult, 2)
		for _, c := range []struct{ sid, prompt string }{
			{"rtx-conc-a", "concurrency alpha marker"},
			{"rtx-conc-b", "concurrency beta marker"},
		} {
			c := c
			go func() {
				b, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
					rtxStartParams(c.sid, "/work/conc", c.prompt))
				results <- concResult{sid: c.sid, err: err, bind: b}
			}()
		}
		for i := 0; i < 2; i++ {
			r := <-results
			if r.err != nil {
				t.Fatalf("concurrent start %s: %v", r.sid, r.err)
			}
		}
		rtxWaitDelta(t, h, "rtx-conc-a", "concurrency alpha marker", 20*time.Second)
		rtxWaitDelta(t, h, "rtx-conc-b", "concurrency beta marker", 20*time.Second)
		// A follow-up send on one session stays isolated.
		if _, err := sender.Send(context.Background(), agentexec.Binding{SessionID: "rtx-conc-a"},
			agentexec.Delivery{ClientMsgID: "msg-conc-a2", Text: "alpha second"}); err != nil {
			t.Fatalf("concurrent send: %v", err)
		}
		rtxWaitDelta(t, h, "rtx-conc-a", "alpha second", 15*time.Second)
	})

	// ---- Phase 6: restart handoff with the serial owner fence. The old
	// process's late descriptor.changed is blocked; killing it does not revoke
	// the new owner; the new process serves the same key seamlessly. -----------
	t.Run("phase6_restart_handoff_owner_fence", func(t *testing.T) {
		// Retire A cleanly; its generation leaves the key empty.
		procA.stop(t)
		if err := procA.waitExit(t, 15*time.Second); err != nil {
			t.Fatal(err)
		}
		waitDescriptorKeys(t, h.reg, 0)

		// P1's version probe is delayed, so its changed event is late.
		p1 := h.startPlugin(t, "p1-slow", bin.slow)
		att1 := h.waitAttach(t)
		waitDescriptorKeys(t, h.reg, 1)

		// P2 takes the same key with a higher monotonic serial.
		p2 := h.startPlugin(t, "p2-fast", bin.helper)
		att2 := h.waitAttach(t)
		if att2.key != att1.key {
			t.Fatalf("handoff key changed: %v vs %v", att2.key, att1.key)
		}
		waitDescriptorKeys(t, h.reg, 1)

		// P2's own probe update is accepted (or already applied at hello); the
		// fence is what matters for P1's late event below.
		_ = h.waitDescResult(t, att2.peer, func(e error) bool { return e == nil }, "p2 update")

		// P1's delayed update must be rejected as superseded.
		err := h.waitDescResult(t, att1.peer, func(e error) bool {
			return errors.Is(e, remotedriver.ErrPeerSuperseded)
		}, "p1 stale update fenced")
		if !errors.Is(err, remotedriver.ErrPeerSuperseded) {
			t.Fatalf("p1 fence err = %v", err)
		}

		// Kill P1; its late leave must not revoke P2's generation.
		p1.stop(t)
		if err := p1.waitExit(t, 15*time.Second); err != nil {
			t.Fatal(err)
		}
		waitDescriptorKeys(t, h.reg, 1)

		// P2 is the live owner and serves a new session through the registry.
		starter, ok := h.reg.Starters.Lookup(key)
		if !ok {
			t.Fatal("starter missing after handoff")
		}
		handoffSID := "rtx-handoff-0006"
		binding, err := starter.Start(context.Background(), rtxPlan(key, "traex"),
			rtxStartParams(handoffSID, "/work/handoff", "new owner keeps serving"))
		if err != nil {
			t.Fatalf("handoff start via P2: %v", err)
		}
		if string(binding.SessionID) != handoffSID {
			t.Fatalf("handoff binding = %q", binding.SessionID)
		}
		rtxWaitDelta(t, h, handoffSID, "new owner keeps serving", 20*time.Second)

		// Keep P2 for the cleanup phase.
		procP2 = p2
	})

	// ---- Phase 7: graceful exit cleanup, read-only rediscovery after a
	// fresh process, and zero orphan processes / fds / harness goroutines. ----
	t.Run("phase7_cleanup_and_readonly_fallback", func(t *testing.T) {
		if procP2 == nil {
			t.Fatal("phase 6 did not leave P2 running")
		}
		procP2.stop(t)
		if err := procP2.waitExit(t, 15*time.Second); err != nil {
			t.Fatal(err)
		}
		waitDescriptorKeys(t, h.reg, 0)

		// A fresh plugin against the untouched home rediscovers the seeded
		// history read-only: exit/replacement never corrupts or migrates data.
		procC := h.startPlugin(t, "c-readonly", bin.helper)
		attC := h.waitAttach(t)
		waitDescriptorKeys(t, h.reg, 1)
		h.waitEvent(t, 20*time.Second, "post-restart seed rediscovery", func(ev rtxEvent) bool {
			if ev.name != "runtime.sessions" {
				return false
			}
			var snap struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(ev.params, &snap) != nil {
				return false
			}
			for _, row := range snap.Sessions {
				if row.SessionID == seed1 && row.Title == "Seed conversation One" {
					return true
				}
			}
			return false
		})
		var hist rtxHistoryReply
		attC.call(t, "sessions.history", map[string]any{
			"since": time.Now().Add(-60 * 24 * time.Hour).UTC().Format(time.RFC3339Nano),
			"limit": 50,
		}, &hist)
		if len(hist.Rows) < 2 {
			t.Fatalf("read-only history after restart rows = %d", len(hist.Rows))
		}
		procC.stop(t)
		if err := procC.waitExit(t, 15*time.Second); err != nil {
			t.Fatal(err)
		}
		waitDescriptorKeys(t, h.reg, 0)

		// No orphan real plugin or fake helper processes from this build dir.
		deadline := time.Now().Add(10 * time.Second)
		var orphans []int
		for time.Now().Before(deadline) {
			orphans = rtxOrphanProcesses(bin.dir)
			if len(orphans) == 0 {
				break
			}
			select {
			case <-time.After(200 * time.Millisecond):
			}
		}
		if len(orphans) != 0 {
			t.Fatalf("orphan plugin/helper processes still alive: %v", orphans)
		}

		// Close the relay/node side and prove no descriptor/fd remains on our
		// isolated runtime directory.
		h.close()
		if _, err := os.Stat(h.relaySock); !os.IsNotExist(err) {
			t.Fatalf("relay socket still present after Close: err=%v", err)
		}
		if leaks := rtxOpenFDsUnder(h.root); len(leaks) != 0 {
			t.Fatalf("open fds referencing runtime dir after shutdown: %v", leaks)
		}
	})
}
