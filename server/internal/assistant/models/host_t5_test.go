package models

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The host's device layer and the root's test helpers that the models' device tests use (models_via, launcher_model_quota
// and capacity, moved from the root package for #7891). Names that another move may add too carry the suffix T5.

// setDevsT5 is the root's s.devs = d: the device layer the host answers from now on (nil: none, as the root's tests'
// Service has). The first one also gives the nil Host the root's nodeSessionsWhere (deviceSessionsHostT5), which
// serviceHost.NodeSessionsWhere asks once there is a device layer.
func (h *serviceHost) setDevsT5(d DeviceLayer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.devs = d
	if h.serviceHostStub.Host == nil {
		h.serviceHostStub.Host = deviceSessionsHostT5{h: h}
	}
}

// deviceSessionsHostT5 is the nil Host with the root's nodeSessionsWhere (fleet_machines.go): the sessions of machine
// keep accepts, read from a device layer that keeps the machines' session lists, and how many its node listed. Every
// other method is the nil Host's, and so is this one for a device layer that keeps no lists (the root's viaDevs, whose
// nil Devices would panic there too).
type deviceSessionsHostT5 struct {
	Host
	h *serviceHost
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (deviceSessionsHostT5) PhysicalDeviceLayer() DeviceLayer { return nil }

func (s deviceSessionsHostT5) NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int) {
	d, ok := s.h.DeviceLayer().(sessionListsT5)
	if !ok {
		return s.Host.NodeSessionsWhere(machine, keep)
	}
	listed := 0
	kept, _ := d.SessionsWhere(machine, func(sess *proto.Session) bool {
		listed++
		return keep(sess)
	})
	return kept, listed
}

// NodeSession is the root's nodeSession (fleet_machines.go): the device layer's session row when the layer keeps the
// machines' session lists, as the root's fleetDevs does. Otherwise it is the hub's row, as before: no moved test reads
// a session through a device layer that keeps none.
func (h *serviceHost) NodeSession(machine, id string) (proto.Session, bool) {
	if d, ok := h.DeviceLayer().(sessionListsT5); ok {
		return d.Session(machine, id)
	}
	return h.FakeBase.NodeSession(machine, id)
}

// sessionListsT5 is what the root's Devices answers of the machines' session lists (devices.Session and
// devices.SessionsWhere).
type sessionListsT5 interface {
	Session(machine, id string) (proto.Session, bool)
	SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool)
}

// The root's placement notes (placement.go): each notes on the placement ctx carries, and does nothing on a context
// that carries none. The root's placement is its own, so no test here can hand one in: these answer as the root does
// for a context.Background().

func (h *serviceHost) PlacementHit(context.Context, string, string, i18n.Args) {}

func (h *serviceHost) PlacementCandidate(context.Context, string, *int) {}

func (h *serviceHost) PlacementReason(context.Context, string) {}

// LatestTurnError is the root's latestTurnError (fleet.go): the error a session's last turn ended on and its kind.
func (h *serviceHost) LatestTurnError(sess proto.Session) (text, kind string) {
	return latestTurnErrorT5(sess)
}

// LimitOfTurn is the root's limitOfTurn (limit_fallback.go): what a session's last turn says of a usage limit.
func (h *serviceHost) LimitOfTurn(sess proto.Session) proto.Session {
	out := proto.Session{TurnErrorResetsAt: sess.TurnErrorResetsAt, UpdatedAt: sess.UpdatedAt}
	out.TurnError, out.TurnErrorKind = latestTurnErrorT5(sess)
	decorateLimitT5(&out)
	return out
}

func latestTurnErrorT5(sess proto.Session) (text, kind string) {
	kind = strings.TrimSpace(sess.TurnErrorKind)
	if text := strings.TrimSpace(sess.TurnError); text != "" {
		return text, kind
	}
	if text := strings.TrimSpace(sess.LastText); assistantwire.CutOff(text) {
		return text, kind
	}
	if kind != "" {
		return "", kind
	}
	return "", ""
}

// decorateLimitT5 is limitwait.DecorateLimit (the root's decorateLimit), with its usageLimitTurnText.
func decorateLimitT5(sess *proto.Session) {
	if sess.TurnErrorKind == "" {
		if kind, _ := transcript.GatewayErrorKind(sess.TurnError, sess.UpdatedAt); kind != "" {
			sess.TurnErrorKind = kind
		} else if usageLimitTurnTextT5(sess.TurnError) {
			sess.TurnErrorKind = proto.TurnErrorUsageLimit
		}
	}
	if sess.TurnError == "" || sess.TurnErrorKind != proto.TurnErrorUsageLimit {
		sess.TurnErrorResetsAt, sess.TurnErrorResumes, sess.TurnErrorAfterWork = nil, false, false
		return
	}
	if sess.TurnErrorResetsAt == nil {
		if t, ok := UsageLimitResetText(sess.TurnError, sess.UpdatedAt); ok {
			sess.TurnErrorResetsAt = &t
		}
	}
}

func usageLimitTurnTextT5(text string) bool {
	if transcript.UsageLimitText(text) {
		return true
	}
	if kind, _ := proto.CLIErrorKind(text); kind != "" {
		return kind == proto.CLIErrorQuota
	}
	return ClassifyLauncherError(text) == ErrKindUsageLimit
}

func (d *viaDevs) setErr(err error) { d.viaMu.Lock(); d.err = err; d.viaMu.Unlock() }

func (d *viaDevs) lastSaw() proto.ModelHTTPParams {
	d.viaMu.Lock()
	defer d.viaMu.Unlock()
	return d.saw
}

// fleetDevsT5 is the root's fleetDevs (testkit_fleet), the part of it the models read (DeviceLayer) and the session
// lists: machines with the sessions their nodes list, and a capacity snapshot a test sets.
type fleetDevsT5 struct {
	mu          sync.Mutex
	machines    map[string]*fleetNodeT5
	order       []string
	capacity    proto.CapacitySnapshot // what CapacitySnapshot answers (capacity_host_test.go)
	accounts    []proto.UsageAccount
	gateways    proto.GatewayAccounts
	gatewayURLs map[string]string // source id → gateway base URL (UsageGatewaySourceForURL)
}

type fleetNodeT5 struct {
	name, home string
	sessions   []proto.Session
	connected  time.Time
	// call answers the node's methods (nil: {}); calls are the ones it got.
	call  func(method string, params json.RawMessage) (any, error)
	calls []fleetCallT5
}

type fleetCallT5 struct {
	method string
	params json.RawMessage
}

func newFleetDevsT5() *fleetDevsT5 { return &fleetDevsT5{machines: map[string]*fleetNodeT5{}} }

// add puts a machine on the devices.
func (d *fleetDevsT5) add(id, name string) *fleetNodeT5 {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := &fleetNodeT5{name: name, home: "/home/u"}
	d.machines[id] = n
	d.order = append(d.order, id)
	return n
}

// setSessions is the node's list now (as devices keeps it before the manager is told).
func (d *fleetDevsT5) setSessions(id string, list []proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range list {
		list[i].MachineID = id
	}
	d.machines[id].sessions = list
}

func (d *fleetDevsT5) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.machines[id] != nil
}

func (d *fleetDevsT5) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	n := d.machines[id]
	if n == nil {
		d.mu.Unlock()
		return nil, devices.ErrNoMachine
	}
	n.calls = append(n.calls, fleetCallT5{method, params})
	call := n.call
	d.mu.Unlock()
	if call == nil {
		switch method {
		case assistantwire.DeviceSessionsList:
			d.mu.Lock()
			list := append([]proto.Session(nil), n.sessions...)
			d.mu.Unlock()
			return json.Marshal(map[string]any{"sessions": list})
		case devicewire.MethodSessionsExists:
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			d.mu.Lock()
			exists := false
			for _, s := range n.sessions {
				if proto.SessionNamesID(s, p.SessionID) {
					exists = true
					break
				}
			}
			d.mu.Unlock()
			return json.Marshal(map[string]any{"exists": exists})
		}
		return json.RawMessage(`{}`), nil
	}
	out, err := call(method, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (d *fleetDevsT5) Canonical(id string) string { return id }

// Summary is the machine's entry in the devices' list, found without the others as the devices do.
func (d *fleetDevsT5) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil || !slices.Contains(d.order, id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: n.name, Home: n.home, Online: true, Reachable: true}, true
}

// SessionsWhere copies out only what keep accepts, as the devices do.
func (d *fleetDevsT5) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil {
		return nil, false
	}
	var out []proto.Session
	for i := range n.sessions {
		if keep(&n.sessions[i]) {
			out = append(out, n.sessions[i])
		}
	}
	return out, true
}

// Session finds one session in place, as devices.Session does.
func (d *fleetDevsT5) Session(id, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.machines[id]; n != nil {
		for i := range n.sessions {
			if n.sessions[i].SessionID == session {
				return n.sessions[i], true
			}
		}
	}
	return proto.Session{}, false
}

func (d *fleetDevsT5) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.machines[id]; n != nil {
		return n.connected
	}
	return time.Time{}
}

func (d *fleetDevsT5) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.capacity
}

func (d *fleetDevsT5) UsageAccounts(context.Context) []proto.UsageAccount {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]proto.UsageAccount(nil), d.accounts...)
}

func (d *fleetDevsT5) UsageGatewayAccounts() proto.GatewayAccounts {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gateways
}

func (d *fleetDevsT5) UsageGatewaySourceForURL(baseURL string) (string, bool) {
	want := NormalGatewayEndpoint(baseURL)
	if want == "" {
		return "", false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	matched := ""
	for src, raw := range d.gatewayURLs {
		if NormalGatewayEndpoint(raw) != want {
			continue
		}
		if matched != "" && matched != src {
			return "", false
		}
		matched = src
	}
	return matched, matched != ""
}

// saturatedT5 is the root's saturated (testkit_fleet): a pool of provider with no account free until recovery.
func saturatedT5(provider string, recovery time.Time, stale bool) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{
		Provider: provider, Accounts: 2, Available: 0, EarliestRecovery: &recovery, Stale: stale,
	}}}
}

// waitForT5 is the root's waitFor (testkit_task): poll ok until it holds, failing the test after 30 seconds.
func waitForT5(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(min(time.Since(start)+time.Millisecond, 10*time.Millisecond)) { // sleep-ok: poll interval of a deadline loop, doubling from 1 ms to 10 ms: most conditions hold within a few ms (#26136)
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// sealedKeyT5 is the root's sealedKey (testkit_models): key sealed with the models' secret.
func sealedKeyT5(t *testing.T, s *Component, key string) string {
	t.Helper()
	sealed, err := s.SealKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// putMachineKeysT5 is the root's putMachineKeys (models_import_test): the per-computer keys saved as keys.
func putMachineKeysT5(t *testing.T, s *Component, keys ...MachineKey) {
	t.Helper()
	if err := s.PutSetting(context.Background(), LaunchersMachineKeysKey, keys); err != nil {
		t.Fatal(err)
	}
}

// withFreshGatewayCatalogT5 is the root's withFreshGatewayCatalog (testkit_models): launcher with a gateway catalog
// read just now that lists its own model.
func withFreshGatewayCatalogT5(t *testing.T, launcher StoredLauncher) StoredLauncher {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"synced_at": time.Now(), "models": []proto.ProviderModel{{ID: launcher.Model}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &launcher.GatewayCatalog); err != nil {
		t.Fatal(err)
	}
	return launcher
}
