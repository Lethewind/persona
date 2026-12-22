package node

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"
)

// Universal host helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func (h *stateless) Agent(context.Context, host.PaneRef) (*host.Agent, error) {
	return &host.Agent{Agent: "claude", AgentStatus: proto.StatusUnknown}, nil
}

// stateless is a screenHost whose engine sees claude in front of every pane but reports no state for it, as an Orca
// fork does after the tab's rename until claude's first hook (#4438).
type stateless struct{ screenHost }

func (h *screenHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return h.screen, nil
}

// screenHost is a bareHost whose panes all show screen.
type screenHost struct {
	bareHost
	screen string
}

func newOwnerTmuxTestNode(t *testing.T, status, plain, ansi string, withInbox, withPlugin bool) *ownerTmuxTestNode {
	t.Helper()
	n, f, home := herdrNode(t)
	noPaneEnv(t)
	shortPeerWait(t, 2*time.Second)
	withSubmitGrace(t, 20*time.Millisecond)
	withSubmitWindow(t, 2*time.Second, 20*time.Millisecond)
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))

	transcript := bgTranscript(t, home, home, sidA, "plan")
	var inbox *fakeInbox
	if withInbox {
		inbox = newFakeInbox(t, transcript)
	}
	writeOutsideClaude(t, home, sidA, "cli", status, inbox, map[string]any{"tmux": "orc:@11.%11"})

	pane := &ownerTmuxPane{plain: plain, ansi: ansi}
	pane.confirmRead = func(text string) {
		appendTranscript(t, home, home, sidA, promptLine(home, text, 0))
	}
	n.hosts.Set(append(n.hosts.All(), pane)...)

	var plugin *fakePlugin
	if withPlugin {
		shortPluginWaits(t)
		plugin = startFakePlugin(t, pluginSocket(t, n), sidA, transcript, "submit")
		waitPolling(t, n, sidA)
	}
	f.reset()
	return &ownerTmuxTestNode{n: n, pane: pane, inbox: inbox, plugin: plugin, transcript: transcript}
}

func (h *ownerTmuxPane) sentKeys() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.keys...)
}

func (h *ownerTmuxPane) submitted() []ownerTmuxSubmission {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ownerTmuxSubmission(nil), h.submissions...)
}

func (h *ownerTmuxPane) writeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.writes)
}

func (h *ownerTmuxPane) CanDriveScreen() bool { return true }

func (h *ownerTmuxPane) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return nil, nil
}

func (h *ownerTmuxPane) Prompt(_ context.Context, pane host.PaneRef, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writes = append(h.writes, "prompt")
	h.submissions = append(h.submissions, ownerTmuxSubmission{pane: pane.String(), text: text})
	h.unconfirmed = text
	if h.failReadAfterPrompt {
		h.readErr = errors.New("capture failed after the prompt")
	}
	return nil
}

func (h *ownerTmuxPane) SendKeys(_ context.Context, pane host.PaneRef, keys ...string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writes = append(h.writes, "keys")
	for _, key := range keys {
		h.keys = append(h.keys, pane.String()+":"+key)
		if key == "enter" && h.draft != "" {
			h.submissions = append(h.submissions, ownerTmuxSubmission{pane: pane.String(), text: h.draft})
			h.unconfirmed = h.draft
			h.draft = ""
		}
	}
	return nil
}

func (h *ownerTmuxPane) SendText(_ context.Context, _ host.PaneRef, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writes = append(h.writes, "text")
	h.draft += text
	return nil
}

func (h *ownerTmuxPane) Read(_ context.Context, _ host.PaneRef, opts host.ReadOpts) (string, error) {
	h.mu.Lock()
	text := h.plain
	if opts.ANSI && h.ansi != "" {
		text = h.ansi
	}
	confirm := h.unconfirmed
	h.unconfirmed = ""
	readErr := h.readErr
	h.mu.Unlock()
	if readErr != nil {
		return "", readErr
	}
	if confirm != "" {
		h.confirmRead(confirm)
	}
	return text, nil
}

func (h *ownerTmuxPane) Agent(context.Context, host.PaneRef) (*host.Agent, error) {
	return nil, fmt.Errorf("%w: tmux", host.ErrNoAgent)
}

func (h *ownerTmuxPane) Agents(context.Context) ([]host.Agent, error) { return nil, nil }

func (h *ownerTmuxPane) Snapshot(context.Context) (*host.Layout, error) { return &host.Layout{}, nil }

func (h *ownerTmuxPane) Version(context.Context) string {
	return ""
}

func (h *ownerTmuxPane) PaneEnv() string { return "TMUX_PANE" }

func (h *ownerTmuxPane) Kind() string { return host.Tmux }

// ownerTmuxPane is the observable terminal behind an outside Claude's tmux pane. A submission is recorded whether
// the node uses the host's prompt operation or types text and presses Enter. The next screen read makes it visible in
// Claude's transcript, so a send that never does the ordinary post-prompt confirmation read cannot pass as delivered.
type ownerTmuxPane struct {
	mu                  sync.Mutex
	plain, ansi         string
	draft               string
	writes              []string
	keys                []string
	submissions         []ownerTmuxSubmission
	unconfirmed         string
	confirmRead         func(string)
	readErr             error
	failReadAfterPrompt bool
}

func (h *readinessFrames) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	if h.missing {
		return &host.Agent{}, nil
	}
	return h.stateless.Agent(ctx, pane)
}

func (h *readinessFrames) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	frame := h.frames[min(len(h.reads), len(h.frames)-1)]
	h.reads = append(h.reads, time.Now())
	return frame, nil
}

// Reuse the in-memory screen host: virtual-time tests must not wrap a real socket.
// Each read observes a complete captured screen, with a working frame between ready ones.
type readinessFrames struct {
	stateless
	frames  []string
	reads   []time.Time
	missing bool
}

type ownerTmuxTestNode struct {
	n          *Node
	pane       *ownerTmuxPane
	inbox      *fakeInbox
	plugin     *fakePlugin
	transcript string
}

type ownerTmuxSubmission struct {
	pane, text string
}

// Orca's stale-session cases need to reap the process while preserving its on-disk
// session entry. The task-terminal close cases keep their process alive through cleanup.
func idleTerminalTestProcess(t *testing.T, env ...string) (int, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "NODE_TEST_TASK_TERMINAL_IDLE=1")
	cmd.Env = append(cmd.Env, env...)
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		if err := input.Close(); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return cmd.Process.Pid, stop
}

func newSetHost(kind string, agents ...host.Agent) *setHost {
	return &setHost{bareHost: bareHost{kind: kind}, agents: agents, pids: map[string]int{}}
}

// setNode is a node driving the set {herdr, orca} (default herdr) through two setHosts.
func setNode(t *testing.T) (*Node, *setHost, *setHost, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, home := testNode(t)
	hh := newSetHost(host.Herdr, claudeIn(herdrPane, sidShared, proto.StatusWorking))
	oh := newSetHost(host.Orca, claudeIn(orcaPane, sidShared, proto.StatusIdle), claudeIn("orca:t2:l1", sidOnly, proto.StatusIdle))
	n.hosts, n.panes, n.panePIDs = host.NewRegistry(hh, oh), map[string]string{}, map[string]panePID{}
	c := proto.EngineChoice{Hosts: []string{"herdr", "orca"}, Default: "herdr"}
	n.eng.name, n.eng.set = proto.LegacyEngine(c), &c
	return n, hh, oh, home
}

const (
	sidShared = "0d000000-0000-4000-8000-000000000001" // live in a herdr pane and an Orca pane at once
	sidOnly   = "0d000000-0000-4000-8000-000000000002" // live in the Orca pane alone
	herdrPane = "w1:p1"
	orcaPane  = "orca:t1:l1"
)

// setHost is a host for the engine-set tests: its agents (or an error), the pids in each pane, and what it was sent.
type setHost struct {
	bareHost
	mu      sync.Mutex
	agents  []host.Agent
	err     error
	pids    map[string]int // pane ref → the claude's pid
	sent    []string       // pane ref + ": " + text
	calls   int
	looks   int   // PaneProcesses calls
	lookErr error // what PaneProcesses fails with, when set
}

func (h *setHost) Snapshot(context.Context) (*host.Layout, error) {
	return nil, errors.New("no snapshot") // lookAt falls back to Agents
}

func (h *setHost) Agents(context.Context) ([]host.Agent, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	if h.err != nil {
		return nil, h.err
	}
	return slices.Clone(h.agents), nil
}

func (h *setHost) PaneProcesses(_ context.Context, pane host.PaneRef) ([]int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.looks++
	if h.lookErr != nil {
		return nil, h.lookErr
	}
	if pid := h.pids[pane.String()]; pid != 0 {
		return []int{pid}, nil
	}
	return nil, nil
}

func (h *setHost) SendText(_ context.Context, pane host.PaneRef, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, pane.String()+": "+text)
	return nil
}

func (h *setHost) looked() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.looks
}

func (h *setHost) sentText() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sent)
}

// renameHost lists spaces and records the ones it renames.
type renameHost struct {
	bareHost
	spaces  []string
	renamed []string
}

func (h *renameHost) Spaces(context.Context) ([]host.Space, error) {
	var out []host.Space
	for _, id := range h.spaces {
		out = append(out, host.Space{ID: id})
	}
	return out, nil
}

func (h *renameHost) RenameSpace(_ context.Context, space, name string) error {
	h.renamed = append(h.renamed, space+"="+name)
	return nil
}

func (h *renameHost) RenameSlot(context.Context, string, string) error { return nil }

func (h *renameHost) Close(context.Context, host.PaneRef, string, string) error { return nil }

func hostKinds(n *Node) []string {
	var out []string
	for _, h := range n.hosts.All() {
		out = append(out, h.Kind())
	}
	return out
}

type fakeTakeoverLauncherHost struct {
	kind        string
	readText    string
	readBySrc   map[string]string
	readErr     error
	readSources []string
	onRead      func(host.ReadOpts)
	pids        []int
	pidsErr     error
	keysSent    [][]string
	keysErr     error
	paneEnv     string
	workspace   string
}

func (h *fakeTakeoverLauncherHost) Kind() string { return h.kind }

func (h *fakeTakeoverLauncherHost) PaneEnv() string { return h.paneEnv }

func (h *fakeTakeoverLauncherHost) Version(context.Context) string { return "1.0" }

func (h *fakeTakeoverLauncherHost) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{}, nil
}

func (h *fakeTakeoverLauncherHost) Agents(context.Context) ([]host.Agent, error) { return nil, nil }

func (h *fakeTakeoverLauncherHost) Agent(context.Context, host.PaneRef) (*host.Agent, error) {
	return nil, host.ErrNoAgent
}

func (h *fakeTakeoverLauncherHost) Read(_ context.Context, _ host.PaneRef, opts host.ReadOpts) (string, error) {
	h.readSources = append(h.readSources, opts.Source)
	if h.onRead != nil {
		h.onRead(opts)
	}
	if h.readBySrc != nil {
		if text, ok := h.readBySrc[opts.Source]; ok {
			return text, h.readErr
		}
	}
	return h.readText, h.readErr
}

func (h *fakeTakeoverLauncherHost) SendText(context.Context, host.PaneRef, string) error { return nil }

func (h *fakeTakeoverLauncherHost) SendKeys(_ context.Context, _ host.PaneRef, keys ...string) error {
	h.keysSent = append(h.keysSent, slices.Clone(keys))
	return h.keysErr
}

func (h *fakeTakeoverLauncherHost) Prompt(context.Context, host.PaneRef, string) error { return nil }

func (h *fakeTakeoverLauncherHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return slices.Clone(h.pids), h.pidsErr
}

func (h *fakeTakeoverLauncherHost) Spaces(context.Context) ([]host.Space, error) {
	return nil, nil
}

func (h *fakeTakeoverLauncherHost) CreateSpace(context.Context, string, string) (*host.Created, error) {
	return &host.Created{SpaceID: "s1", SlotID: "t1", Pane: host.PaneRef{Kind: h.kind, ID: "p1"}}, nil
}

func (h *fakeTakeoverLauncherHost) CreateSlot(context.Context, string, string, string) (*host.Created, error) {
	return &host.Created{SpaceID: "s1", SlotID: "t1", Pane: host.PaneRef{Kind: h.kind, ID: "p1"}}, nil
}

func (h *fakeTakeoverLauncherHost) Run(context.Context, host.PaneRef, string) error { return nil }

func (h *fakeTakeoverLauncherHost) NameAgent(context.Context, host.PaneRef, string) error {
	return nil
}
