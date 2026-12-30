//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// stubTernHost is an in-memory host.Host of kind host.Tern for core node integration tests without importing the
// engines-extra module.
type stubTernHost struct {
	bareHost
	mu      sync.Mutex
	layout  *host.Layout
	pids    map[string][]int
	capture string
	prompts []string
}

func newStubTernHost(capture string) *stubTernHost {
	agent := host.Agent{
		Cwd:           "/home/me/app",
		ForegroundCwd: "/home/me/app",
		PaneID:        host.PaneRef{Kind: host.Tern, ID: "11"}.String(),
		WorkspaceID:   "4",
		TabID:         "10",
		Title:         "Fix the build",
		RawTitle:      "✳ Fix the build",
		Agent:         "claude",
		AgentStatus:   proto.StatusUnknown,
	}
	return &stubTernHost{
		bareHost: bareHost{kind: host.Tern},
		layout: &host.Layout{
			Spaces: []host.Space{{ID: "4", Label: "Default", Number: 1}},
			Slots:  []host.Slot{{ID: "10", SpaceID: "4", Label: "1", Number: 1}},
			Panes:  []host.Agent{agent},
			Agents: []host.Agent{agent},
		},
		pids:    map[string][]int{"11": {101, 100}},
		capture: capture,
	}
}

func (h *stubTernHost) Snapshot(context.Context) (*host.Layout, error) { return h.layout, nil }
func (h *stubTernHost) Agents(context.Context) ([]host.Agent, error)   { return h.layout.Agents, nil }
func (h *stubTernHost) PaneProcesses(_ context.Context, pane host.PaneRef) ([]int, error) {
	return h.pids[pane.ID], nil
}
func (h *stubTernHost) Read(_ context.Context, _ host.PaneRef, _ host.ReadOpts) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.capture, nil
}
func (h *stubTernHost) Prompt(_ context.Context, pane host.PaneRef, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prompts = append(h.prompts, pane.ID+":"+text)
	return nil
}

// Beside herdr (the default host), a Tern session is renamed in Tern, and a herdr workspace still in herdr.
func TestRenameSpaceInTheHostListingIt(t *testing.T) {
	n, _ := testNode(t)
	hh := &renameHost{bareHost: bareHost{kind: host.Herdr}, spaces: []string{"w1"}}
	th := &renameHost{bareHost: bareHost{kind: host.Tern}, spaces: []string{"4"}}
	n.hosts = host.NewRegistry(hh, th)
	c := proto.EngineChoice{Hosts: []string{"herdr", "tern"}, Default: "herdr"}
	n.eng.name, n.eng.set = proto.LegacyEngine(c), &c
	for _, id := range []string{"4", "w1"} {
		if _, err := request(t, n, "space.rename", map[string]any{"workspace_id": id, "name": "work"}); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if !slices.Equal(th.renamed, []string{"4=work"}) {
		t.Errorf("tern renames %q", th.renamed)
	}
	if !slices.Equal(hh.renamed, []string{"w1=work"}) {
		t.Errorf("herdr renames %q", hh.renamed)
	}
}

// A node driving Tern lists the claude in block 11 as its session (by the pid's sessions file), in Tern's session and
// tab, and sends to it through the host's Prompt after reading its screen.
func TestTernSessionListedAndSent(t *testing.T) {
	n, _, home := herdrNode(t)
	n.claudeTiming.Grace = 50 * time.Millisecond
	th := newStubTernHost(screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	n.hosts = host.NewRegistry(th)
	n.eng.name = proto.EngineTern
	writeTranscript(t, home, "/home/me/app", sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, 101, sidA)
	s := byID(listSessions(t, n))[sidA]
	if s.PaneID != "tern:11" || s.Host != "tern" || s.SpaceKind != "tern" || s.SpaceID != "4" || s.SlotID != "10" {
		t.Fatalf("listed %+v", s)
	}
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"}); err != nil {
		t.Fatal(err)
	}
	th.mu.Lock()
	prompts := slices.Clone(th.prompts)
	th.mu.Unlock()
	if !slices.Equal(prompts, []string{"11:hello"}) {
		t.Errorf("prompts %q", prompts)
	}
}

// Tern reports no agent state, so a Claude in a Tern block takes its state from Claude Code's sessions/<pid>.json, or
// from a dialog on its resting screen when no status is written.
func TestTernClaudeTakesItsOwnStatus(t *testing.T) {
	old := paneDialogEvery
	paneDialogEvery = 0
	t.Cleanup(func() { paneDialogEvery = old })
	n, _, home := herdrNode(t)
	th := newStubTernHost(screenFixture(t, "claude-2.1.312-empty-162.txt"))
	n.hosts = host.NewRegistry(th)
	n.eng.name = proto.EngineTern
	claudeSays := func(status string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"pid": 101, "sessionId": sidA, "status": status})
		if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", "101.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeClaudePID(t, home, 101, sidA)
	claudeSays("idle")
	if s := byID(listSessions(t, n))[sidA]; s.PaneID != "tern:11" || s.Status != proto.StatusIdle {
		t.Fatalf("before its first message: %s %s", s.PaneID, s.Status)
	}

	now := time.Now().UTC()
	prompt := `{"type":"user","message":{"role":"user","content":"pick a colour"},"uuid":"u1","timestamp":"` + now.Format(time.RFC3339Nano) + `"}`
	ask := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{"questions":[{"question":"Which colour?","header":"Colour","options":[{"label":"Red"},{"label":"Blue"}],"multiSelect":false}]}}]},"uuid":"a1","parentUuid":"u1","timestamp":"` + now.Format(time.RFC3339Nano) + `"}`
	writeTranscript(t, home, "/home/me/app", sidA, now, prompt, ask)
	for _, tc := range []struct{ says, want string }{{"waiting", proto.StatusBlocked}, {"busy", proto.StatusWorking}} {
		claudeSays(tc.says)
		if s := byID(listSessions(t, n))[sidA]; s.Status != tc.want {
			t.Errorf("claude says %s: %s, want %s", tc.says, s.Status, tc.want)
		}
	}
	answer := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Red"}]},"uuid":"r1","parentUuid":"a1","timestamp":"` + now.Format(time.RFC3339Nano) + `"}`
	reply := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Red."}]},"uuid":"a2","parentUuid":"r1","timestamp":"` + now.Format(time.RFC3339Nano) + `"}`
	duration := `{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a2","durationMs":2000,"timestamp":"` + now.Format(time.RFC3339Nano) + `"}`
	writeTranscript(t, home, "/home/me/app", sidA, now.Add(time.Second), prompt, ask, answer, reply, duration)
	forgetMetas(n) // a growing transcript is read again at most every metaMinInterval
	claudeSays("idle")
	if s := byID(listSessions(t, n))[sidA]; s.Status != proto.StatusDone {
		t.Errorf("the turn ended: %s, want done", s.Status)
	}

	writeClaudePID(t, home, 101, sidA) // no status
	th.mu.Lock()
	th.capture = screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt")
	th.mu.Unlock()
	waitWithin(t, 2*time.Second, "a dialog on a resting Claude's screen, with no status of its own, to block it", func() bool {
		s := byID(listSessions(t, n))[sidA]
		return s.Status == proto.StatusBlocked && strings.HasPrefix(s.AttentionReason, "We're changing auto mode")
	})
}

// A claude in a Tern block names its block in TERN_PANE: while Tern lists a claude in that pane it is Tern's
// (claudebg.go claudeInPane), not also an outside session of an ordinary terminal.
func TestClaudeInATernBlockIsTerns(t *testing.T) {
	n, _, _ := herdrNode(t)
	old := paneEnvOfPID
	paneEnvOfPID = func(int) map[string]string { return map[string]string{ternPaneEnv: "42"} }
	t.Cleanup(func() { paneEnvOfPID = old })
	if got := n.enginePaneRefs(paneEnvOfPID(7)); !slices.Equal(got, []string{"tern:42"}) {
		t.Fatalf("pane refs %v", got)
	}
	n.mu.Lock()
	seedHostAnswer(n, host.Tern, 1, []host.Agent{{Agent: "claude", PaneID: "tern:42"}}, nil)
	n.mu.Unlock()
	if !n.claudeInPane(claudeProc{pid: 7, Entrypoint: "cli"}) {
		t.Error("a claude in a block Tern lists is not Tern's")
	}
}

// TestEnginesExtraDisabledDegradesCleanly verifies the degradation contract when engines-extra is switched off
// (or excluded by build tags): node.info keeps the wire entries with Available=false without calling external
// binaries, core engines work normally, and selecting Tern/Rex returns a clear error without panicking.
func TestEnginesExtraDisabledDegradesCleanly(t *testing.T) {
	useWatchDrivers(t)
	if _, ok := engineport.Get(nodeModules()); ok {
		t.Fatal("engineport.Get returned ok=true with engines-extra switched off")
	}
	probeExtraEngines = true
	n, _, _ := herdrNode(t)
	t.Cleanup(n.engLists.Wait)
	ctx := t.Context()
	byID := map[string]proto.Engine{}
	for _, e := range n.engines(ctx, "") {
		byID[e.ID] = e
	}
	choice := proto.EngineChoice{Hosts: []string{proto.EngineHerdr, proto.EngineTern, proto.EngineRex}, Default: proto.EngineHerdr}
	hs := engineHostsFor(choice, nil)
	if len(hs) != 1 || hs[0].Kind() != host.Herdr {
		t.Fatalf("disabled hosts: %v, want only herdr", hs)
	}
	for _, eng := range []string{proto.EngineTern, proto.EngineRex} {
		if row := byID[eng]; row != (proto.Engine{ID: eng, Name: proto.EngineNames[eng]}) {
			t.Errorf("disabled %s: %+v", eng, row)
		}
		if err := n.useEngine(ctx, eng); err == nil || !strings.Contains(err.Error(), "engines-extra") {
			t.Errorf("useEngine(%q) with module off = %v, want clear engines-extra error", eng, err)
		}
	}
	for _, kind := range []string{proto.EngineHerdrCore, proto.EngineOrca} {
		if err := n.useEngine(ctx, kind); err != nil {
			t.Fatalf("core engine %s failed with engines-extra off: %v", kind, err)
		}
	}

	// Even a conflicting provider cannot replace Orca's factory or probe.
	partial := engineport.NewDrivers(watchDriver(host.Tern), watchDriver(host.Orca))
	extraEngines = func() (engineport.Drivers, bool) { return partial, true }
	rows := n.engines(ctx, "")
	if _, ok := engineDrivers.host(host.Orca, nil).(*orcaHost); !ok || rows[3] != byID[host.Orca] {
		t.Fatalf("extra driver shadowed Orca: %+v", rows[3])
	}
	if rows[4] != (proto.Engine{ID: "tern", Name: "Tern", Available: true, Version: "test"}) || rows[5] != byID[host.Rex] {
		t.Fatalf("partial registration: %+v", rows)
	}
	err := n.useEngine(ctx, host.Rex)
	if err == nil || !strings.Contains(err.Error(), "no driver") || n.engine() != host.Orca || engineDrivers.host(host.Rex, nil) != nil {
		t.Fatalf("missing driver changed the selection: %s, %v", n.engine(), err)
	}
}

type watchStubHost struct {
	*launchHost
	open, starts atomic.Int32
}

func newWatchHost(kind string) *watchStubHost {
	return &watchStubHost{launchHost: &launchHost{setHost: newSetHost(kind)}}
}

func (h *watchStubHost) Watch(ctx context.Context, _ []host.PaneRef, _ func(bool)) error {
	h.starts.Add(1)
	h.open.Add(1)
	defer h.open.Add(-1)
	<-ctx.Done()
	return ctx.Err()
}

// The live module switch removes Tern and Rex together and restores only those hosts.
func TestEnginesExtraRuntimeSwitch(t *testing.T) {
	useWatchDrivers(t, "module."+testExtraModule)

	n, herdr, orca := startNode(t)
	core, tern, rex := newWatchHost(host.HerdrCore), newWatchHost(host.Tern), newWatchHost(host.Rex)
	n.hosts.Set(herdr, core, orca, tern, rex)
	n.eng.set.Hosts = append(n.eng.set.Hosts, host.Tern, host.Rex)
	n.panes.AcceptLayout(n.panes.View().Epoch(), host.HerdrCore, 0, panes.NewLayout(nil, nil, nil, nil, time.Time{}))
	termContexts := make(map[string]context.Context)
	corePanes := map[string]string{"herdr": herdrPane, "orca": orcaPane, "core": "herdr-core:1"}
	for id, pane := range corePanes {
		seedLiveAgent(n, id, claudeIn(pane, id, proto.StatusWorking))
	}
	seedLiveAgent(n, "tern", claudeIn("tern:11", "tern", proto.StatusWorking))
	seedLiveAgent(n, "rex", claudeIn("rex:block:old", "rex", proto.StatusWorking))
	for _, id := range []string{"herdr", "orca", "core", "tern", panePrefix + "rex:block:old"} {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		termContexts[id] = ctx
		n.terms.Set(id, newTestStream(cancel, nil))
	}
	n.eng.mu.Lock()
	n.resetSignals()
	n.eng.mu.Unlock()
	n.watchEngine(t.Context())
	waitFor(t, "all three watchers to open", func() bool {
		return core.open.Load() == 1 && tern.open.Load() == 1 && rex.open.Load() == 1
	})

	configureNode(t, n, map[string]any{"hub_features": []string{moduleswitch.Marker}})
	if !slices.Equal(n.hosts.All(), []host.Host{herdr, core, orca}) {
		t.Fatalf("off: registry has %v", n.hosts.All())
	}
	waitFor(t, "the extra watchers to stop", func() bool { return tern.open.Load() == 0 && rex.open.Load() == 0 })
	for _, kind := range []string{host.Tern, host.Rex} {
		if _, ok := n.watcherSignal(kind); ok {
			t.Errorf("off: %s still has a watcher signal", kind)
		}
	}
	n.mu.Lock()
	for id, pane := range corePanes {
		if n.panes.View().Agent(id).PaneID != pane || n.terms.Of(id) == nil || termContexts[id].Err() != nil {
			t.Errorf("off: lost %s session or stream", id)
		}
	}
	if _, ok := n.panes.View().LayoutOf(host.HerdrCore); !ok || len(maps.Collect(n.panes.View().Layouts())) != 1 || n.panes.View().AgentCount() != len(corePanes) {
		t.Errorf("off: agents %v, layouts=%d", n.panes.View().AgentsSnapshot(), len(maps.Collect(n.panes.View().Layouts())))
	}
	n.mu.Unlock()
	for _, id := range []string{"tern", panePrefix + "rex:block:old"} {
		if n.terms.Of(id) != nil || termContexts[id].Err() != context.Canceled {
			t.Errorf("off: %s terminal stream survived", id)
		}
	}

	configureNode(t, n, map[string]any{"hub_features": []string{moduleswitch.Marker, "module." + testExtraModule}})
	for _, old := range []*watchStubHost{tern, rex} {
		fresh, ok := n.hosts.Get(old.Kind()).(*watchStubHost)
		if !ok || fresh == old {
			t.Fatalf("on again: no fresh %s host (got %v)", old.Kind(), fresh)
		}
		waitFor(t, "the new "+old.Kind()+" watcher to open", func() bool { return fresh.open.Load() == 1 })
	}
	if n.hosts.Get(host.HerdrCore) != core || core.starts.Load() != 1 || core.open.Load() != 1 {
		t.Error("core host or its watcher changed")
	}
	if n.terms.Of("core") == nil || termContexts["core"].Err() != nil {
		t.Error("the core terminal stream was stopped")
	}
}

func watchDriver(kind string) engineport.Driver {
	return engineport.NewDriver(kind, func(engineLog) *watchStubHost { return newWatchHost(kind) },
		func(context.Context) (bool, string) { return true, "test" })
}

// gatedTernHost is a Tern stub whose Snapshot waits on release once entered is closed, so a test can change the
// registry while a refresh is asking it.
type gatedTernHost struct {
	*stubTernHost
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *gatedTernHost) Snapshot(ctx context.Context) (*host.Layout, error) {
	h.once.Do(func() { close(h.entered) })
	select {
	case <-h.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return h.stubTernHost.Snapshot(ctx)
}

// TestEnginesExtraStaleHostRefreshDropped: a refresh asking a Tern host that the engines-extra switch took out of the
// registry meanwhile (or replaced with a fresh one) does not write the old host's agents or layout back (#20028).
func TestEnginesExtraStaleHostRefreshDropped(t *testing.T) {
	n, _ := testNode(t)
	n.panePIDs = map[string]panePID{}
	core := newSetHost(host.HerdrCore)
	old := &gatedTernHost{stubTernHost: newStubTernHost(""), entered: make(chan struct{}), release: make(chan struct{})}
	n.hosts = host.NewRegistry(core, old)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() { errCh <- n.refreshHosts(ctx, old) }()
	<-old.entered
	if err := n.refreshHosts(ctx, core); err != nil || ctx.Err() != nil || core.calls != 1 {
		t.Fatalf("core refresh while Tern was blocked: calls=%d, err=%v, context=%v", core.calls, err, ctx.Err())
	}
	// The switch goes off while the refresh waits on the old host: it leaves the registry and its state is dropped.
	n.hosts.Set(core)
	n.detachHostViews([]string{host.Tern})
	close(old.release)
	if err := <-errCh; err != nil && !errors.Is(err, panes.ErrEngineChanged) {
		t.Fatalf("refresh of the removed host = %v", err)
	}
	// A refresh started after the removal, with the old host still in hand, sees the same epoch: only the registry
	// check keeps it out.
	if err := n.refreshHosts(ctx, old); err != nil {
		t.Fatalf("late refresh of the removed host = %v", err)
	}
	if err := n.refreshHostForPaneStrict(ctx, old, "tern:11"); !errors.Is(err, errHostGone) {
		t.Fatalf("strict refresh of the removed host = %v, want errHostGone", err)
	}
	agents := n.panes.View().HostAnswered(host.Tern)
	_, layout := n.panes.View().LayoutOf(host.Tern)
	listed := n.panes.View().AgentCount() // the core host has no agents
	if agents || layout || listed != 0 {
		t.Fatalf("removed tern host written back: hostAgents=%v layout=%v agents=%d", agents, layout, listed)
	}

	// Switched back on, a fresh Tern host is the registered one: the old instance's answers stay out, the fresh one's
	// come in.
	fresh := newStubTernHost("")
	n.hosts.Set(core, fresh)
	if err := n.refreshHosts(ctx, old); err != nil {
		t.Fatalf("refresh of the replaced host = %v", err)
	}
	agents = n.panes.View().HostAnswered(host.Tern)
	if agents {
		t.Fatal("replaced tern host's answer written back")
	}
	if err := n.refreshHosts(ctx, fresh); err != nil {
		t.Fatalf("refresh of the fresh host = %v", err)
	}
	got := len(slices.Collect(n.panes.View().HostAgentsOf(host.Tern)))
	if got != 1 {
		t.Fatalf("fresh tern host agents = %d, want 1", got)
	}
}

const testExtraModule = "engines-extra-use-lock-test"

var extraPortForTest = sync.OnceValue(func() *moduleswitch.Port[engineport.Drivers] {
	port := moduleswitch.NewPort[engineport.Drivers]("node/engineport/use-lock-test")
	port.Provide(testExtraModule, engineport.NewDrivers(watchDriver(host.Tern), watchDriver(host.Rex)))
	return port
})

func useWatchDrivers(t *testing.T, flags ...string) {
	t.Helper()
	port := extraPortForTest()
	prevExtra, prevHub, prevProbe := extraEngines, hubModules.Load(), probeExtraEngines
	extraEngines = func() (engineport.Drivers, bool) { return port.Get(nodeModules()) }
	t.Cleanup(func() {
		extraEngines, probeExtraEngines = prevExtra, prevProbe
		hubModules.Store(prevHub)
	})
	setHubModules(append([]string{moduleswitch.Marker}, flags...))
}

func TestEnginesExtraSavedChoiceSurvivesReconnect(t *testing.T) {
	useWatchDrivers(t)
	n, herdr, orca := startNode(t)
	t.Cleanup(n.engLists.Wait)
	n.sessionListingPending.Store(true)
	cwd := t.TempDir()
	sessions := []struct{ id, kind, pane string }{{sidA, host.Tern, "tern:11"}, {sidB, host.Rex, "rex:block:old"}}
	for _, s := range sessions {
		n.state.put(s.id, sessionState{Pane: s.pane, Cwd: cwd, Launcher: "claude"})
		// Even before the saved engine choice arrives, its missing driver must not redirect a resume.
		_, err := request(t, n, "session.start", map[string]any{"resume_session_id": s.id})
		code, data := refusalOf(t, err)
		if code != engineMissing || data["engine"] != s.kind || data["delivered"] != "none" ||
			herdr.asked()+orca.asked() != 0 {
			t.Errorf("resume %s: %v, herdr=%d orca=%d", s.pane, data, herdr.asked(), orca.asked())
		}
	}
	choice := proto.EngineChoice{Hosts: []string{host.HerdrCore, host.Tern, host.Rex}, Default: host.HerdrCore}
	if _, err := request(t, n, "engine.use", map[string]any{"hosts": choice.Hosts, "default": choice.Default}); err != nil {
		t.Fatal(err)
	}
	core := n.hosts.Get(host.HerdrCore)
	if core == nil || n.hosts.Get(host.Tern) != nil || n.hosts.Get(host.Rex) != nil {
		t.Fatalf("hosts before the handoff = %v", n.hosts.All())
	}
	configureNode(t, n, map[string]any{"machine_id": "computer", "hub_features": []string{moduleswitch.Marker}})
	for _, s := range sessions {
		_, err := request(t, n, "session.start", map[string]any{"resume_session_id": s.id})
		if !isRefusal(err, engineMissing) || !strings.Contains(err.Error(), proto.EngineNames[s.kind]) {
			t.Fatalf("resume without %s: %v", s.kind, err)
		}
		if err := n.sendText(t.Context(), s.pane, "hello"); err == nil || !strings.Contains(err.Error(), s.kind) {
			t.Errorf("input to %s without its driver: %v", s.pane, err)
		}
	}
	// An older hub publishes no module marker. The selected drivers become available again.
	configureNode(t, n, map[string]any{"machine_id": "computer", "hub_features": []string{}})
	for _, s := range sessions {
		launcher, ok := n.hosts.Get(s.kind).(*watchStubHost)
		start := map[string]any{"cwd": cwd, "host": s.kind, "prompt": "hi"}
		for i, args := range []map[string]any{start, {"resume_session_id": s.id}} {
			_, err := request(t, n, "session.start", args)
			code, data := refusalOf(t, err)
			if !ok || launcher.asked() != i+1 || code != engineMissing || data["engine"] != s.kind || data["reason"] != engineUnavailable {
				t.Fatalf("%v on %s: %v, %v", args, s.kind, err, data)
			}
		}
		if got, _ := n.state.get(s.id); !reflect.DeepEqual(got, sessionState{Pane: s.pane, Cwd: cwd, Launcher: "claude"}) {
			t.Fatalf("resume changed the saved %s session: %+v", s.kind, got)
		}
	}
	if !proto.SameEngineChoice(n.engineChoice(), choice) || n.machineID != "computer" || n.hosts.Get(host.HerdrCore) != core {
		t.Fatalf("changed node configuration: choice %v, machine %q", n.engineChoice(), n.machineID)
	}
	n.hosts.Set(core, newSetHost(host.Tern)) // present, without host.Launcher
	if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": sidA}); !isRefusal(err, engineMissing) {
		t.Fatalf("resume without a launcher: %v", err)
	}
}

func TestEnginesExtraRuntimeAvailabilityReports(t *testing.T) {
	useWatchDrivers(t, "module."+testExtraModule)
	probeExtraEngines = true
	on := []string{moduleswitch.Marker, "module." + testExtraModule}
	off := []string{moduleswitch.Marker}

	n, _ := testNode(t)
	events := hubEvents(t, n, proto.EventEnginesChanged)
	n.engRep.extraKick = make(chan struct{}, 1)
	core := proto.Engine{ID: proto.EngineHerdr, Name: proto.EngineNames[proto.EngineHerdr], Available: true, Version: "test"}
	n.engRep.said([]proto.Engine{core, ternEngine(t.Context()), rexEngine(t.Context())})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.watchEngineReports(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })

	for i, features := range [][]string{off, on} {
		configureNode(t, n, map[string]any{"hub_features": features})
		waitFor(t, "the changed engine availability", func() bool { return len(events()) > i })
		var msg proto.EnginesChanged
		if err := json.Unmarshal(events()[i], &msg); err != nil {
			t.Fatal(err)
		}
		if len(msg.Engines) != 3 || msg.Engines[0] != core {
			t.Fatalf("report changed the core row: %+v", msg.Engines)
		}
		if wantOn := i == 1; msg.Engines[1].Available != wantOn || msg.Engines[2].Available != wantOn {
			t.Errorf("extra engine availability = %+v, want enabled=%t", msg.Engines[1:], wantOn)
		}
	}
}

func TestEnginesExtraTerminalEndReleasesEngineLocks(t *testing.T) {
	useWatchDrivers(t, "module."+testExtraModule)
	n, _ := testNode(t)
	n.sessionListingPending.Store(true)
	n.eng.name = proto.EngineTern
	n.hosts = host.NewRegistry(&bareHost{kind: host.Tern})
	n.terms.Set(panePrefix+"tern:11", newTestStream(func() {}, nil))
	seedHostAnswer(n, host.Herdr, 1, nil, nil)
	seedHostAnswer(n, host.Tern, 1, nil, nil)
	token := bindReadonlyReport(t, n, "tern:11", sidA)

	reader, writer := io.Pipe()
	n.peer = rpc.New("n", writer)
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
		<-done
	})
	go func() {
		defer close(done)
		n.applyHubModules([]string{moduleswitch.Marker})
	}()
	// Once detached, the notification cannot finish until the pipe is read. The engine and node locks
	// must still be available while it waits.
	waitFor(t, "the extra host and terminal to detach", func() bool {
		return n.hosts.Get(host.Tern) == nil
	})
	waitFor(t, "the engine and node locks during the terminal end notification", func() bool {
		if !n.eng.use.TryLock() {
			return false
		}
		defer n.eng.use.Unlock()
		if !n.eng.mu.TryLock() {
			return false
		}
		defer n.eng.mu.Unlock()
		if !n.mu.TryLock() {
			return false
		}
		defer n.mu.Unlock()
		return n.terms.Of(panePrefix+"tern:11") == nil
	})
	if n.readonlyReports.Get().Has(token) {
		t.Fatal("the removed host's pane kept its grant")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
}

// TestEnginesExtraUseChecksSwitchUnderUseLock: engine.use checks the engines-extra switch under n.eng.use, the lock
// node.configure switches it under (applyHubModules), so a switch going off while an engine.use waits its turn makes
// that engine.use fail instead of applying a Tern set the switch no longer allows (#20028).
func TestEnginesExtraUseChecksSwitchUnderUseLock(t *testing.T) {
	useWatchDrivers(t, "module."+testExtraModule)
	n, _, _ := herdrNode(t)
	ctx := t.Context()
	want := proto.EngineChoice{Hosts: []string{proto.EngineHerdrCore, proto.EngineTern}, Default: proto.EngineHerdrCore}

	var extraChecks, unlockedChecks atomic.Int32
	prevExtra := extraEngines
	extraEngines = func() (engineport.Drivers, bool) {
		extraChecks.Add(1)
		if n.eng.use.TryLock() {
			n.eng.use.Unlock()
			unlockedChecks.Add(1)
		}
		return prevExtra()
	}

	// Direct check: useEngineChoice must hold n.eng.use whenever it checks the engines-extra switch.
	if err := n.useEngineChoice(ctx, want); err != nil {
		t.Fatalf("engine.use with switch on = %v", err)
	}
	if extraChecks.Load() == 0 {
		t.Fatal("useEngineChoice never checked extraEngines")
	}
	if got := unlockedChecks.Load(); got != 0 {
		t.Fatalf("extraEngines checked %d time(s) without holding n.eng.use", got)
	}
	if n.hosts.Get(host.Tern) == nil {
		t.Fatal("tern host missing after engine.use with switch on")
	}
	if err := n.useEngine(ctx, proto.EngineHerdrCore); err != nil {
		t.Fatal(err)
	}

	n.eng.use.Lock() // an engine.use or node.configure in progress
	started := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		close(started)
		errCh <- n.useEngineChoice(ctx, want)
	}()
	<-started
	setHubModules([]string{moduleswitch.Marker}) // switched off under n.eng.use before unlocking
	n.eng.use.Unlock()
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "engines-extra") {
		t.Fatalf("engine.use after the switch went off = %v, want engines-extra error", err)
	}
	if n.hosts.Get(host.Tern) != nil {
		t.Fatal("tern host registered while engines-extra is off")
	}

	// node.configure and engine.use racing: whatever order they take, a switched-off module leaves no Tern host.
	for i := range 20 {
		hubModules.Store(&moduleswitch.Set{})
		if err := n.useEngine(ctx, proto.EngineHerdrCore); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-start; _ = n.useEngineChoice(ctx, want) }()
		go func() { defer wg.Done(); <-start; n.applyHubModules([]string{moduleswitch.Marker}) }()
		close(start)
		wg.Wait()
		if _, on := prevExtra(); on {
			t.Fatalf("round %d: engines-extra still on after node.configure switched it off", i)
		}
		if n.hosts.Get(host.Tern) != nil {
			t.Fatalf("round %d: tern host registered while engines-extra is off", i)
		}
	}
	if got := unlockedChecks.Load(); got != 0 {
		t.Fatalf("extraEngines checked %d time(s) without holding n.eng.use", got)
	}
}
