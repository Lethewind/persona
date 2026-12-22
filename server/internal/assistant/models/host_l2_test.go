package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The host's parts and the root's test helpers that the models' launcher health, launcher list cache and candidate
// policy tests use (launcher_health, launcher_list_cache, launcher_health_record_rules, candidate_policy,
// capacity_routing_gaps, launcher_health_runtime, launcher_model_capacity and launcher_model_family, moved from the
// root package for #7891). What earlier moves added to the package is used as it is: from the device tests'
// (host_t5_test.go) the device layer setDevsT5 gives and its fleetDevsT5, the session row, the turn errors, the
// placement notes and waitForT5; from the profile tests' (host_l3_test.go) the gateway quota pool, the logical
// devices' live target and putTierProfilesL3. Names that another move may add too carry the suffix L2. None is a
// method of serviceHost: what the root's host answers and serviceHost does not is rootHostL2's, the nil Host's
// stand-in.

// rootHostL2 is the nil Host with the root's answers (models_wire.go's modelsHost) to what these tests reach and
// serviceHost leaves to the nil Host: the settle delay and how long a
// start waits for a launcher list. It wraps the stand-in setDevsT5 gives the nil Host (deviceSessionsHostT5, the
// root's nodeSessionsWhere), so a host has both whichever of withRootHostL2 and setDevsT5 a test calls first.
// serviceHost's own methods come first, so these answer only where it has none.
type rootHostL2 struct {
	Host
	h *serviceHost
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (rootHostL2) PhysicalDeviceLayer() DeviceLayer { return nil }

// withRootHostL2 gives f's nil Host the root's answers (rootHostL2) once, before the test runs anything on it. It
// wraps what already stands in for the nil Host (deviceSessionsHostT5 when setDevsT5 ran first). On a nil Host it
// wraps a new deviceSessionsHostT5, the stand-in setDevsT5 would give, and a later setDevsT5 keeps it.
func withRootHostL2(f *serviceHost) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch inner := f.serviceHostStub.Host.(type) {
	case rootHostL2:
	case nil:
		f.serviceHostStub.Host = rootHostL2{Host: deviceSessionsHostT5{h: f}, h: f}
	default:
		f.serviceHostStub.Host = rootHostL2{Host: inner, h: f}
	}
}

// AgentStartListTimeout is the root's agentStartListTimeout (tools.go): how long a start waits for its machine's
// launcher list.
func (r rootHostL2) AgentStartListTimeout() time.Duration { return 15 * time.Second }

// SettleDelay is the root's settleDelay (tasks.go): how long a finished turn stays still before it counts as the end.
func (r rootHostL2) SettleDelay(ctx context.Context) time.Duration {
	return time.Duration(r.h.Hello(ctx).DoneDelayMS) * time.Millisecond
}

// launcherHealthHubL2 is the root's launcherHealthHub (testkit_launcher): launcherHealthHub with the root's answers
// (withRootHostL2).
func launcherHealthHubL2(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f := launcherHealthHub(t)
	withRootHostL2(f)
	return s, f
}

// launcherHealthHubOnL2 is the root's launcherHealthHubOn (testkit_launcher): launcherHealthHub with the component made
// by mk (newStorelessService keeps plans in memory; with no database the model settings stay as they are, so tasks
// name the launcher), with the root's answers (withRootHostL2).
func launcherHealthHubOnL2(t *testing.T, mk func(*testing.T, *serviceHost) *Component) (*Component, *serviceHost) {
	t.Helper()
	wasStagger := HealthStagger
	HealthStagger = 40 * time.Millisecond // the real one would add half a minute to every round here
	t.Cleanup(func() { HealthStagger = wasStagger })
	f := newFakeHub().withMachine()
	f.sessions["l4"], f.sessions["box"] = nil, nil
	f.devices = []assistantwire.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "l4", Name: "l4", Home: "/home/me", SSHHost: "l4-ssh", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true},
	}
	f.launcherList = []proto.Launcher{{Name: "work"}}
	f.checks = map[string]proto.LauncherCheck{
		"l4/work": {Agent: "claude", Error: `API Error: 400 Bare Claude model name cannot be routed`},
	}
	f.hello.Agents.LauncherHealth.Enabled = new(true) // off unless hub.json says so
	withRootHostL2(f)
	s := mk(t, f)
	if s.host.Store() != nil {
		setModel(t, s, "agent.new", assistantwire.ModelBinding{Provider: "launcher.work"})
	}
	return s, f
}

// checkHooksL2 are the root fake hub's launchers.check and launchers.repair parts that serviceHost has no field for:
// onCheck runs inside each launchers.check, under the hub's lock, after the check is noted; checkedAt is when each
// check was answered; repairs are the launchers.repair calls' params, repairRes their answer (nil: the node has no
// such method) and onRepair runs, under the hub's lock, before a repair answers.
type checkHooksL2 struct {
	onCheck   func(f *serviceHost)
	checkedAt []time.Time
	repairs   []map[string]any
	repairRes *proto.LauncherRepair
	onRepair  func(f *serviceHost)
}

// checkHooksOnL2 has f's nodes answer launchers.check and launchers.repair as the root's fake hub does (fake_test.go),
// with the hooks it returns: serviceHost's own answer to a check (f.checks, else it works) after the hooks', and an
// unknown launchers.repair unless the test sets repairRes. The answers run under f.mu, as the root's do.
func checkHooksOnL2(f *serviceHost) *checkHooksL2 {
	k := &checkHooksL2{}
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(device string, params json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(params, &a)
		name, _ := a["name"].(string)
		f.checked = append(f.checked, device+"/"+name)
		if k.onCheck != nil {
			k.onCheck(f)
		}
		k.checkedAt = append(k.checkedAt, time.Now())
		turn := a["assistant_turn"] == true && launcherAgent(name) == "claude"
		if c, ok := f.checks[device+"/"+name]; ok {
			c.AssistantTurn = c.AssistantTurn || turn
			return c, nil
		}
		return proto.LauncherCheck{OK: true, Agent: launcherAgent(name), Model: "m", Answer: "ok", AssistantTurn: turn}, nil
	})
	f.answerNode(assistantwire.DeviceLaunchersRepair, func(_ string, params json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(params, &a)
		k.repairs = append(k.repairs, a)
		if k.repairRes == nil {
			return nil, errors.New("unknown method launchers.repair")
		}
		if k.onRepair != nil {
			k.onRepair(f)
		}
		return k.repairRes, nil
	})
	return k
}

// hostL2 is the host with the root's answers that serviceHost's own or its FakeBase's would shadow in rootHostL2:
// launchers.list with the root fake hub's gate (fakeHub.launcherGate: when set, each answer waits until it closes or
// the call gives up), a machine's list for a start in its engine host when the call names one
// (fakeHub.hostLaunchers), and a test's own answer to every launchers.list in the hub's place (onLaunchersList, the
// root's hubOver deviceCall in TestLauncherListCacheServesStaleWhileRefreshing). A test makes it the component's host
// (useHostL2) before it runs anything on the component.
type hostL2 struct {
	*serviceHost
	gate            chan struct{}
	hostLaunchers   map[string][]proto.Launcher
	onLaunchersList func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error)
}

// useHostL2 is the root's s.hub = h: s's host from now on is a hostL2 on f.
func useHostL2(s *Component, f *serviceHost) *hostL2 {
	h := &hostL2{serviceHost: f}
	s.host = h
	return h
}

func (h *hostL2) Call(ctx context.Context, device, method string, params, out any) error {
	if method != assistantwire.DeviceLaunchersList {
		return h.serviceHost.Call(ctx, device, method, params, out)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	p := assistantwire.DeviceCall{Device: device, Method: method, Params: raw}
	var res json.RawMessage
	if h.onLaunchersList != nil {
		res, err = h.onLaunchersList(ctx, p)
	} else {
		res, err = h.launchersList(ctx, p)
	}
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// launchersList is the root fake hub's launchers.list (fake_test.go) where the gate or a host's list is set: the call
// is noted and its machine looked up as every node call is (serviceHost.deviceCall), it waits for the gate with the
// hub unlocked, and then answers from the hub's lists as they are then. Without either it is serviceHost's, and so
// is what the root's hub answered before its gate: a test's own answer (answerNode) and a read of the external
// launchers.
func (h *hostL2) launchersList(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	f := h.serviceHost
	var a map[string]any
	_ = json.Unmarshal(p.Params, &a)
	f.mu.Lock()
	gate, hosts, answered := h.gate, h.hostLaunchers, f.nodes[assistantwire.DeviceLaunchersList] != nil
	f.mu.Unlock()
	if (gate == nil && hosts == nil) || answered || a["source"] == proto.ExternalLauncherSource {
		return f.deviceCall(ctx, p)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p)
	if _, ok := f.sessions[p.Device]; !ok {
		return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, p.Device)
	}
	if gate != nil {
		f.mu.Unlock()
		select {
		case <-gate:
		case <-ctx.Done():
			f.mu.Lock()
			return nil, ctx.Err()
		}
		f.mu.Lock()
	}
	if host, _ := a["host"].(string); host != "" {
		if l, ok := h.hostLaunchers[p.Device]; ok {
			return json.Marshal(map[string]any{"launchers": l, "host": host, "host_runtime": true})
		}
	}
	if l, ok := f.zshrc[p.Device]; ok {
		return json.Marshal(map[string]any{"launchers": l})
	}
	if f.launcherList == nil {
		return nil, errors.New("no launcher list here")
	}
	return json.Marshal(map[string]any{"launchers": f.launcherList})
}

// countLauncherListRPCsL2 is the root's countLauncherListRPCs (testkit_launcher): the launchers.list calls to machine
// ("": to any).
func countLauncherListRPCsL2(f *serviceHost, machine string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceLaunchersList && (machine == "" || call.Device == machine) {
			n++
		}
	}
	return n
}

// launcherListTestClockL2 is the root's launcherListTestClock (testkit_launcher): s's launcher list cache on a clock
// the test moves forward with the function it returns.
func launcherListTestClockL2(s *Component) func(time.Duration) {
	var mu sync.Mutex
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	s.models.LauncherLists.UseClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
}

// routingRigL2 is the root's routingRig (testkit_models): a manager with two machines, a settings store and a fleet
// fake whose usage, capacity and gateway inventory a test controls.
func routingRigL2(t *testing.T) (*Component, *fleetDevsT5) {
	t.Helper()
	f := newFakeHub()
	f.devices = []assistantwire.Device{
		{ID: "m1", Name: "m1", Home: "/home/me", Online: true, Reachable: true},
		{ID: "m2", Name: "m2", Home: "/home/me", Online: true, Reachable: true},
	}
	d := newFleetDevsT5()
	d.add("m1", "m1")
	d.add("m2", "m2")
	withRootHostL2(f)
	f.setDevsT5(d)
	return newComponentOn(t, f, &platformtest.MemStore{}), d
}

// putRcLaunchersL2 is the root's putRcLaunchers (testkit_models): machine → launchers stored as the last-seen rc-file
// list (launchers.zshrc).
func putRcLaunchersL2(t *testing.T, s *Component, seen map[string][]proto.Launcher) {
	t.Helper()
	if err := s.PutSetting(context.Background(), LaunchersZshrcKey, seen); err != nil {
		t.Fatal(err)
	}
}

// pickerServiceL2 is the root's pickerService (testkit_models): an assistant on machine server, which lists claude and
// fast, with one profile in use.
func pickerServiceL2(t *testing.T, tiers map[string]ModelTier) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "fast", Model: "m-fast"}}
	withRootHostL2(f)
	s := newTestService(t, f)
	putTierProfilesL3(t, s, "economy", tiers, nil)
	return s, f
}

// testResolveL2 is the root's Service.testResolve (testkit_models): in resolved as agent_start's draft, on any
// machine, with no presence check, for a caller that may do everything.
func testResolveL2(s *Component, ctx context.Context, in assistantwire.LaunchDraftInput, skipDefaults bool) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	return s.ResolveLaunch(ctx, LaunchResolveReq{
		Draft: in, DraftFn: launchadapt.DraftFromAgentStart, SkipModelDefaults: skipDefaults, AllowUnlistedMachine: true, SkipPresenceCheck: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
}
