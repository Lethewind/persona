package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/memtrim"
	"github.com/nwverse/persona/server/internal/rpc"
)

// putEntry lazily allocates a registry on its first write. The caller holds its registry lock.
func putEntry[K comparable, V any](dst *map[K]V, key K, value V) {
	if *dst == nil {
		*dst = make(map[K]V)
	}
	(*dst)[key] = value
}

// The manager bus carries bidirectional JSON-line RPC over authenticated WebSockets. Only the current connection may publish.

// busCall returns a typed RPC error to its caller and receives at least an empty JSON object.
type busCall func(h *Hub, ctx context.Context, c *busConn, params json.RawMessage) (any, error)

// busEvent takes one event a service published. It runs in the connection's read loop, so it must not block.
type busEvent func(h *Hub, c *busConn, params json.RawMessage)

var (
	busMethods = map[string]busCall{}
	busEvents  = map[string]busEvent{}
)

// handleBus registers a post-handshake method at init.
func handleBus(method string, fn busCall) {
	if _, dup := busMethods[method]; dup || method == busHello {
		panic("bus: method registered twice: " + method)
	}
	busMethods[method] = fn
}

// handleTypedBus binds wire types while preserving each method's invalid-parameter error prefix.
func handleTypedBus[P, R any](method buswire.Method[P, R], invalidPrefix string, fn func(*Hub, context.Context, *busConn, P) (R, error)) {
	handleTypedBusWithDecoder(method, func(_ *busConn, params json.RawMessage) (P, error) {
		var p P
		if err := json.Unmarshal(params, &p); err != nil {
			return p, &rpc.Error{Code: bus.CodeInvalidParams, Message: invalidPrefix + err.Error()}
		}
		return p, nil
	}, fn)
}

func handleTypedBusWithDecoder[P, R any](method buswire.Method[P, R], decode func(*busConn, json.RawMessage) (P, error), fn func(*Hub, context.Context, *busConn, P) (R, error)) {
	handleBus(method.Name, func(h *Hub, ctx context.Context, c *busConn, params json.RawMessage) (any, error) {
		p, err := decode(c, params)
		if err != nil {
			return nil, err
		}
		out, err := fn(h, ctx, c, p)
		if err != nil {
			return nil, err
		}
		return out, nil
	})
}

// handleBusEvent registers a one-way message at init.
func handleBusEvent(event string, fn busEvent) {
	if _, dup := busEvents[event]; dup {
		panic("bus: event registered twice: " + event)
	}
	busEvents[event] = fn
}

func init() {
	handleBus(bus.MethodPing, func(*Hub, context.Context, *busConn, json.RawMessage) (any, error) { return map[string]any{}, nil })
	handleTypedBus(assistantwire.ManagerHandoverMethod, assistantwire.MethodManagerHandover+": ", (*Hub).handleManagerHandover)
}

// busHello is the handshake: the only call a connection may make before it went through.
const busHello = assistantwire.MethodHello

// busAssistant is the manager identity the assistant connects as.
const busAssistant = assistantwire.AssistantID

var errBusOffline = errors.New("not connected to the bus")

// errBusDropped marks a dispatched request whose outcome is unknown.
var errBusDropped = fmt.Errorf("dropped while the call was out: %w", errBusOffline)

type busState struct {
	audience               socketAudience // app-side recipients, guarded by Hub.mu
	mu                     sync.Mutex
	live                   map[*busConn]struct{} // every open connection, handshake or not
	current                map[string]*busConn   // the roster: identity id -> the connection whose handshake went through last
	probation              map[string]*busConn   // Stage-A probation successor connections awaiting handover confirm
	componentPrefixes      map[string]string     // prefix -> owning component identity id, sticky across reconnects until revoked
	hangUpSeq              uint64
	lastHangUp             map[string]uint64
	stopping               bool
	settingsCopyAdmissions sync.Map // settingsCopyAdmissionKey -> *settingsCopyAdmission
	// Tests shorten these; zero is the protocol's (internal/bus).
	pingEvery, pingTimeout, helloTimeout time.Duration
	maxMessage                           int
	stats                                *busStats
	counters                             causaltrace.BusCounters
	// idents keeps the identities instead of h.store (tests without Postgres).
	idents busStore
	// A failed lookup backs off new dials until storeDown (UnixNano).
	storeErrLog     everyMinute
	storeDown       atomic.Int64
	voidErrLog      everyMinute
	broadcastGapLog everyMinute
	// onBroadcastDeliver is an optional test hook invoked in drainBroadcasts before each delivery.
	onBroadcastDeliver func()
	// saidOld: the managers already said to be from before manager.json (no config.own), once each while the hub runs.
	saidOld map[string]bool
	// rosterGen numbers the roster changes (busRosterChanged): an older list never goes out after a newer one.
	rosterGen atomic.Uint64
	// needsYouDelay overrides the inbox-count debounce in tests.
	needsYouPush  bool
	needsYouDelay time.Duration
	// seen holds per-identity serialized SeeBusIdentity persistence state (including deferred writes during quiesce).
	seen           bus.SeenTracker[db.BusIdentity]
	epochs         bus.EpochTracker
	handover       bus.HandoverHold
	childProbation hubedge.ChildProbationTracker
}

// busConn is one service connection.
type busConn struct {
	ctx          context.Context // canceled before disconnect persistence starts
	broadcasts   *bus.BroadcastQueue
	ident        db.BusIdentity
	instanceTag  string
	busEpoch     atomic.Int64
	ws           *websocket.Conn
	peer         *rpc.Peer
	helloed      chan struct{} // closed once a handshake went through
	once         sync.Once
	closing      sync.Once
	tokenRevoked atomic.Bool // the identity was removed while the socket may still be closing
	probation    atomic.Bool // Stage-A handover probation slot (never replaces current until confirmed)

	lanesAllowed   atomic.Bool          // the accepted hello offered lanes
	fleetListEpoch atomic.Pointer[byte] // a distinct token for each accepted hello, with no reference to the connection
	// healthDeepUnsupported caches CodeUnknownMethod on assistant.health_deep for this connection (carrier/N-1).
	healthDeepUnsupported atomic.Bool

	// mutesSettled: its first word after the handshake was heard, and the mutes went once more (fleet_link.go).
	mutesSettled atomic.Bool
	// pinsSettled: likewise, for the hub's pins (fleet.pins, pinsSettle).
	pinsSettled atomic.Bool
	// deletedSettled: likewise, for the hub's session deletion notes (fleet.deleted_sessions, deletedSessionsSettle).
	deletedSettled atomic.Bool
	// clientsSettled: likewise, and it was told what the apps can take (fleet.clients, clientsSettle).
	clientsSettled atomic.Bool
	// devicesHelloPending: number of in-flight managerHello calls on c that have accepted c into bus.current
	// and are still preparing its initial devices config.
	devicesHelloPending atomic.Int32

	// proofKey authenticates extension requests relayed by this connection.
	proofKey string

	// extensionOwnerProfile is the latest accepted profile on this connection for legacy extension authorization.
	extensionOwnerProfile atomic.Pointer[assistantwire.Profile]

	// guarded by busState.mu
	presence busPresence
	replaced bool // a newer connection of the identity took over
	ended    bool
	// The two reported views expire with the connection.
	inboxNeedsYou inboxCounts
	countsView    json.RawMessage

	// roster is the managers event on its way to it (sendRoster): the newest list, its number and the one sent last.
	roster bus.RosterSender[busManagerBrief]
}

// busPresence is a connected identity as the roster has it: who, and where its handshake says it runs.
type busPresence struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	Name           string `json:"name"`
	Host           string `json:"host,omitempty"`
	MachineUID     string `json:"machine_uid,omitempty"`
	OS             string `json:"os,omitempty"`
	Arch           string `json:"arch,omitempty"`
	Deploy         string `json:"deploy,omitempty"`
	Version        string `json:"version,omitempty"`
	PendingRestart bool   `json:"pending_restart,omitempty"`
	// Switch is its manager.status switch object, with titles and refs (the roster shows it redacted).
	Switch *assistantwire.SwitchStatus `json:"-"`
	// Capabilities are the latest names from manager.hello or manager.status (assistantwire.Capability*).
	Capabilities []string `json:"capabilities,omitempty"`
	// Features are the hello's flags, with the module subset updated by manager.status.
	Features []string  `json:"features,omitempty"`
	Since    time.Time `json:"since"`
	// component is the immutable declaration from a component's latest hello.
	component *componentInfo
	// tasksKernel is the opt-in from the latest accepted snapshot on this connection.
	tasksKernel bool
	writerEpoch int64
	probation   bool
}

// close sends the close frame saying why; the read loop then ends the connection.
func (c *busConn) close(code websocket.StatusCode, reason string) {
	c.closing.Do(func() {
		if c.ws != nil {
			go func() { _ = c.ws.Close(code, reason) }()
		}
	})
}

// storeDownFor is how long after a failed token lookup the bus answers 503 without another.
var storeDownFor = 2 * time.Second

// busLookupTimeout bounds a token lookup; one that runs out is the store not answering (storeDown).
var busLookupTimeout = 5 * time.Second

// everyMinute lets one thing through a minute (a log line).
type everyMinute = bus.EveryMinute

// busRoutes stays local to each hub and authenticates with service credentials.
func (h *Hub) busRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+bus.Path, h.serveBus)
	mux.HandleFunc("GET "+devicewire.DevelopmentPackagesPath+"/{commit}/{version}/{file}", h.serveDevelopmentPackage)
	h.relayRoutes(mux) // the manager's second channel: the connections relayed to it (devices_relay.go)
}

// busCaller authenticates the header token and applies the public-ingress failure budget.
func (h *Hub) busCaller(w http.ResponseWriter, r *http.Request, roles ...string) (db.BusIdentity, bool) {
	public := h.sourceOf(r) == sourcePublic
	if public && r.TLS == nil && !h.cfg.Security.AllowPublicPlaintext && !h.managerProxyHTTPS(r) {
		h.securityError(w, r, http.StatusForbidden, "tls_required", 0)
		return db.BusIdentity{}, false
	}
	if public && h.authRateLimited(w, r, false) {
		return db.BusIdentity{}, false
	}
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if h.bus.storeDown.Load() > time.Now().UnixNano() {
		writeErrCode(w, http.StatusServiceUnavailable, bus.CodeStoreUnavailable, errors.New("the hub cannot check tokens right now"))
		return db.BusIdentity{}, false
	}
	// A disconnected caller cannot cancel the lookup and put the whole store into backoff.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), busLookupTimeout)
	ident, ok, err := h.busIdentity(lookup, tok)
	cancel()
	if err != nil && r.Context().Err() != nil {
		return db.BusIdentity{}, false // the client is gone: nobody to answer, and nothing said about the store
	}
	if err != nil {
		// A store outage is retryable and must never count as a bad credential.
		if h.bus.storeErrLog.Allow(time.Now()) {
			h.busSlog().Error("bus: looking the token up", slog.String("event", "token_lookup_failed"), slog.Any("reason", err))
		}
		h.bus.storeDown.Store(time.Now().Add(storeDownFor).UnixNano())
		writeErrCode(w, http.StatusServiceUnavailable, bus.CodeStoreUnavailable, errors.New("the hub cannot check tokens right now"))
		return db.BusIdentity{}, false
	}
	if ok && slices.Contains(roles, ident.Role) {
		return ident, true
	}
	failures := 0
	if public {
		failures = h.devtok.failures.fail(authSourceKey(r), time.Now(), h.cfg.Security)
	}
	code := ""
	if strings.HasPrefix(tok, busTokenPrefix) {
		code = bus.CodeTokenRevoked // a bus token the hub has no identity for: revoked, or replaced by a new one
	}
	h.securityError(w, r, http.StatusUnauthorized, code, failures)
	return db.BusIdentity{}, false
}

func (h *Hub) serveBus(w http.ResponseWriter, r *http.Request) {
	h.bus.mu.Lock()
	beforeAuth := h.bus.hangUpSeq
	h.bus.mu.Unlock()
	ident, ok := h.busCaller(w, r, bus.RoleManager, bus.RoleComponent)
	if !ok {
		return
	}
	if !h.enterWS() {
		http.Error(w, "hub stopping", http.StatusServiceUnavailable)
		return
	}
	defer h.wsHandlers.Done()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // services are not browsers: no Origin to check
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	// Keep reading until the reason-bearing close completes.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	limit := h.busMaxMessage()
	conn := bus.NewConn(ctx, ws)
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ") // the one busCaller took
	c := &busConn{ctx: ctx, ident: ident, instanceTag: bus.SanitizeInstanceTag(r.Header.Get(bus.HeaderBusInstance)), proofKey: extwire.ProofKey(tok), ws: ws, peer: rpc.New("h", conn), helloed: make(chan struct{})}
	h.observeBus(c)
	c.peer.AcceptTrace = true
	bus.EnableManagerLanes(c.peer)
	c.peer.AcceptLanes = func() bool { return c.lanesAllowed.Load() && h.busCurrent(c) }
	bus.ApplyLimits(c.peer, limit, ident.ID, h.logf)
	// These manager calls can cancel their downstream work.
	c.peer.Cancels = map[string]bool{assistantwire.MethodFleetAsk: true, assistantwire.MethodFleetAskPrepared: true, extwire.MethodHubCall: true, devicewire.MethodFileCall: true, devicewire.MethodRetireCall: true, devicewire.MethodReadCall: true, devicewire.MethodTerminalOutput: true, devicewire.MethodSSHProbe: true, assistantwire.MethodSettingsCopyTarget: true}
	c.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return h.busRequest(ctx, c, method, params)
	}
	c.peer.OnEventContext = func(ctx context.Context, event string, params json.RawMessage) {
		h.busEventContext(ctx, c, event, params)
	}
	if code, reason := h.busAdd(c, beforeAuth); code != 0 {
		_ = ws.Close(code, reason)
		return
	}
	defer h.busEnded(c)
	const (
		busBroadcastQueueMax = 64
		busBroadcastMaxBytes = 8 << 20
	)
	var workers sync.WaitGroup
	c.broadcasts = bus.NewBroadcastQueue(busBroadcastQueueMax, min(int64(limit), busBroadcastMaxBytes))
	defer func() { cancel(); c.broadcasts.Close(); workers.Wait() }()
	workers.Go(func() { h.drainBroadcasts(c) })
	workers.Go(func() {
		err := conn.Keepalive(ctx, c.peer, durationOr(h.bus.pingEvery, bus.PingEvery), durationOr(h.bus.pingTimeout, bus.PingTimeout))
		if ctx.Err() == nil {
			h.busSlog().Warn("bus: hanging up", slog.String("event", "keepalive_hangup"), slog.String("manager", ident.ID), slog.Any("reason", err))
			_ = ws.CloseNow()
		}
	})
	workers.Go(func() {
		limit := durationOr(h.bus.helloTimeout, bus.HelloTimeout)
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-c.helloed:
		case <-ctx.Done():
		case <-timer.C:
			h.busSlog().Warn("bus: no handshake in time; hanging up", slog.String("event", "hello_timeout"), slog.String("manager", ident.ID), slog.Duration("limit", limit))
			c.close(bus.CloseRefused, "no handshake in time")
		}
	})
	_ = c.peer.Serve(ctx, conn)
}

// The relay pool also accepts a non-positive timing override as "use the default".
func durationOr(d, fallback time.Duration) time.Duration { return cmp.Or(max(0, d), fallback) }

func (h *Hub) busMaxMessage() int {
	return cmp.Or(max(0, h.bus.maxMessage), bus.MaxMessage)
}

// busRequest is the connection's dispatcher: its handshake, then busMethods on the current connection only.
func (h *Hub) busRequest(ctx context.Context, c *busConn, method string, params json.RawMessage) (any, error) {
	if len(params) == 0 || string(params) == "null" {
		params = json.RawMessage(`{}`)
	}
	if method == busHello {
		if c.ident.Role == bus.RoleComponent {
			return h.componentHello(ctx, c, params)
		}
		return h.managerHello(ctx, c, params)
	}
	if !h.busCurrent(c) {
		if h.busProbation(c) && (method == bus.MethodPing || method == assistantwire.MethodManagerHandover) {
			return busMethods[method](h, ctx, c, params)
		}
		return nil, &rpc.Error{Code: bus.CodeStaleConnection, Message: "say " + busHello + " on the current connection first"}
	}
	h.settleBus(c)
	fn, ok := busMethods[method]
	if !ok || c.ident.Role == bus.RoleComponent && method != "ping" {
		return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown method " + clip(method, 80)}
	}
	return fn(h, ctx, c, params)
}

func (h *Hub) settleBus(c *busConn) {
	h.mutesSettle(c)
	h.pinsSettle(c)
	h.deletedSessionsSettle(c)
	h.clientsSettle(c)
}

func (h *Hub) busSlog() *slog.Logger { return causaltrace.NewLogfAdapter(h.logf, "bus") }

func (h *Hub) busEvent(c *busConn, event string, params json.RawMessage) {
	h.busEventContext(context.Background(), c, event, params)
}

func (h *Hub) busEventContext(ctx context.Context, c *busConn, event string, params json.RawMessage) {
	if !h.busCurrent(c) || (c.ident.Role == bus.RoleComponent && event != assistantwire.EventBroadcast) {
		return
	}
	h.settleBus(c)
	if event == assistantwire.EventBroadcast {
		h.busBroadcastContext(ctx, c, params)
		return
	}
	if f := busEvents[event]; f != nil {
		f(h, c, params)
	}
}

// refuse answers a handshake it will not take and hangs up a moment later, once the answer went out.
func (c *busConn) refuse(h *Hub, err error) (any, error) {
	h.busSlog().Warn("bus: hanging up", slog.String("event", "hello_refused"), slog.String("manager", c.ident.ID), slog.Any("reason", err))
	time.AfterFunc(200*time.Millisecond, func() { c.close(bus.CloseRefused, "wrong identity") })
	return nil, &rpc.Error{Code: bus.CodeWrongIdentity, Message: err.Error()}
}

// busManagerHello contains the presence fields retained from manager.hello.
type busManagerHello struct {
	ID                     string   `json:"id"`
	Host                   string   `json:"host"`
	MachineUID             string   `json:"machine_uid,omitempty"`
	OS                     string   `json:"os"`
	Arch                   string   `json:"arch"`
	Deploy                 string   `json:"deploy"`
	Version                string   `json:"version"`
	PendingRestart         bool     `json:"pending_restart,omitempty"`
	Capabilities           []string `json:"capabilities"`
	Features               []string `json:"features"`
	ProjectReviewAppInputs *bool    `json:"project_review_app_inputs,omitempty"`
	WriterEpoch            int64    `json:"writer_epoch,omitempty"`
	Probation              bool     `json:"probation,omitempty"`
	Handover               int64    `json:"handover,omitempty"`
}

// busHelloReply hands this manager its roster, profile and owned machines.
type busHelloReply struct {
	Name      string            `json:"name"`
	Role      string            `json:"role"`
	Managers  []busManagerBrief `json:"managers"`
	Probation bool              `json:"probation,omitempty"`
	assistantwire.Hello
	assistantwire.BusLanesHello
	assistantwire.BusEpochHello
	assistantwire.ManagerStatusHello
	// Devices: hub.json's machines and what the manager that carries them needs (devices_handover.go); only to it.
	Devices *devicewire.Config `json:"devices,omitempty"`
}

type busManagerBrief struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	Online bool   `json:"online"`
}

func (h *Hub) managerHello(ctx context.Context, c *busConn, params json.RawMessage) (any, error) {
	var p busManagerHello
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	if p.ID != c.ident.ID {
		return c.refuse(h, fmt.Errorf("manager.hello says %q but the token is %q's", clip(p.ID, 64), c.ident.ID))
	}
	capabilities, cut := capabilityList(p.Capabilities)
	features, featuresCut := capabilityList(p.Features)
	helloPending := false
	if c.ident.Role == bus.RoleManager {
		c.devicesHelloPending.Add(1)
		helloPending = true
		defer func() {
			if helloPending {
				c.devicesHelloPending.Add(-1)
			}
		}()
	}
	probation := p.Probation && assistantwire.HotHandoverEnabled()
	if err := h.busAccept(ctx, c, busPresence{Host: clip(p.Host, 200), MachineUID: clip(strings.TrimSpace(p.MachineUID), 80),
		OS: clip(p.OS, 40), Arch: clip(p.Arch, 40), Deploy: clip(p.Deploy, 40), Version: clip(p.Version, 80),
		PendingRestart: p.PendingRestart, Capabilities: capabilities, Features: features, writerEpoch: p.WriterEpoch, probation: probation}); err != nil {
		return nil, err
	}
	if !probation {
		appInputs := p.ProjectReviewAppInputs != nil && *p.ProjectReviewAppInputs &&
			slices.Contains(p.Capabilities, assistantwire.CapabilityProjectReview)
		if err := h.setProjectReviewAppInputs(ctx, c.ident.ID, appInputs); err != nil {
			h.logf("bus: [%s] project review App inputs not saved: %v", c.ident.ID, err)
		}
		if slices.Contains(p.Capabilities, assistantwire.CapabilityProjectReview) {
			h.pokeProjectReviewOwners()
		}
	}
	for _, l := range []struct {
		what      string
		kept, cut []string
	}{{"capabilities", capabilities, cut}, {"features", features, featuresCut}} {
		if len(l.cut) > 0 {
			h.logf("bus: [%s] hello names %d %s and the hub keeps %d: dropped %s (raise maxManagerCapabilities)",
				c.ident.ID, len(l.kept)+len(l.cut), l.what, maxManagerCapabilities, strings.Join(l.cut[:min(len(l.cut), 8)], ", "))
		}
	}
	if c.ident.Role == bus.RoleManager && !slices.Contains(p.Capabilities, assistantwire.CapabilityConfigOwn) {
		h.bus.mu.Lock()
		said := h.bus.saidOld[c.ident.ID]
		putEntry(&h.bus.saidOld, c.ident.ID, true)
		h.bus.mu.Unlock()
		if !said {
			h.logf("bus: [%s] is from before manager.json (no %s): the hello no longer carries the manager's defaults "+
				"(owner, notes, Agents, knowledge base, models), so it runs on its built-in ones and its knowledge base "+
				"does not open; update it", c.ident.ID, assistantwire.CapabilityConfigOwn)
		}
	}
	devices := h.devicesHelloForConn(c.ident.ID, c, helloPending)
	helloPending = false
	reply := busHelloReply{Name: c.ident.Name, Role: c.ident.Role, Managers: h.busManagers(ctx), Probation: probation, Hello: h.assistantHelloFor(ctx, c.ident.ID),
		BusEpochHello:      assistantwire.BusEpochHello{BusEpoch: c.busEpoch.Load()},
		ManagerStatusHello: assistantwire.ManagerStatusHello{LiveManagerStatus: c.ident.Role == bus.RoleManager}, Devices: devices}
	if c.ident.ID == assistantwire.AssistantID && p.Deploy != "child" { // elsewhere, or a service of its own
		reply.LegacyConfig = h.legacyConfig()
	}
	reply.BusLanes = slices.Contains(capabilities, assistantwire.CapabilityBusLanes)
	c.lanesAllowed.Store(reply.BusLanes)
	return reply, nil
}

// maxManagerCapabilities bounds how many capabilities the hub keeps from a manager's hello. A capability past it is
// dropped, so the feature it gates never starts (managerHello logs which). It is a capacity bound (names of at most 64
// bytes), not a ratchet: the built-in manager alone said 33 on 2026-11-24 and 57 on 2026-12-05, and
// TestManagerHelloCapabilitiesFit keeps 8 spare; raise it again when that test says so.
const maxManagerCapabilities = 96

// capabilityList bounds distinct nonempty names and returns overflow names for diagnostics.
func capabilityList(in []string) ([]string, []string) {
	return bus.FilterCapabilityNames(in, maxManagerCapabilities)
}

// busAccept makes c its identity's current connection, and hangs up the one it replaces.
func (p busPresence) where() *db.BusIdentity {
	return &db.BusIdentity{Host: p.Host, MachineUID: p.MachineUID, OS: p.OS, Arch: p.Arch, Deploy: p.Deploy, Version: p.Version}
}

func (p busPresence) sameStatus(other busPresence) bool {
	return p.PendingRestart == other.PendingRestart && reflect.DeepEqual(p.Switch, other.Switch) &&
		bus.SameNameSet(p.Capabilities, other.Capabilities) && bus.SameNameSet(p.Features, other.Features)
}

// busEpochStore is the optional Postgres capability for monotonic bus_epoch allocation.
type busEpochStore interface {
	AdvanceBusEpoch(ctx context.Context, id string, floor int64) (epoch int64, ok bool, err error)
	SyncBusEpochFloor(ctx context.Context, id string, floor int64) error
}

type busWriterEpochStore interface {
	BusWriterEpoch(ctx context.Context, id string) (int64, error)
	SyncBusWriterEpoch(ctx context.Context, id string, epoch int64) (high int64, ok bool, err error)
}

var _ busEpochStore = (*db.DB)(nil)
var _ busWriterEpochStore = (*db.DB)(nil)

func (h *Hub) busEpochStore() busEpochStore { s, _ := h.busStore().(busEpochStore); return s }
func (h *Hub) busWriterEpochStore() busWriterEpochStore {
	s, _ := h.busStore().(busWriterEpochStore)
	return s
}

func (h *Hub) syncBusWriterEpoch(ctx context.Context, id string, epoch int64, persist bool) (int64, bool) {
	ws := h.busWriterEpochStore()
	if ws == nil {
		return 0, true
	}
	return h.bus.handover.SyncWriterEpoch(ctx, id, epoch, persist, busLookupTimeout, h.quiesce.beginOrDefer, h.quiesce.end, ws.BusWriterEpoch, ws.SyncBusWriterEpoch)
}

func (h *Hub) beginChildHandoverHold(ctx context.Context) {
	h.syncBusWriterEpoch(ctx, busAssistant, 0, false)
	_ = h.bus.handover.Begin(busAssistant, 0, 0, bus.DefaultHandoverHoldBudget, func() { h.dropProbationConn(busAssistant, "handover hold timed out") })
}

func (h *Hub) allocateBusEpoch(ctx context.Context, id string) (int64, bool) {
	var advance func(context.Context, string, int64) (int64, bool, error)
	if es := h.busEpochStore(); es != nil {
		advance = es.AdvanceBusEpoch
	}
	return h.bus.epochs.Allocate(ctx, id, busLookupTimeout, h.quiesce.beginOrDefer, h.quiesce.end, advance, h.logf)
}

func (h *Hub) resumeBusEpochs() {
	es := h.busEpochStore()
	if es == nil || len(h.bus.epochs.PendingSync()) == 0 {
		return
	}
	h.nodeWorkers.Go(func() {
		h.bus.epochs.FlushPending(busLookupTimeout, h.quiesce.beginOrDefer, h.quiesce.end, es.SyncBusEpochFloor, h.logf)
	})
}

func (h *Hub) swapActiveBusConnLocked(c *busConn, p busPresence, epoch int64) (old *busConn, prev busPresence, reason string) {
	old = h.bus.current[c.ident.ID]
	if old != nil {
		prev = old.presence
	}
	if old == c {
		p.Since, p.tasksKernel = prev.Since, prev.tasksKernel
	}
	putEntry(&h.bus.current, c.ident.ID, c)
	c.presence = p
	c.busEpoch.Store(epoch)
	c.fleetListEpoch.Store(new(byte))
	if old != nil && old != c {
		old.replaced = true
		self := old.instanceTag != "" && c.instanceTag != "" && old.instanceTag == c.instanceTag
		reason = bus.FormatReplacedReason(epoch, old.busEpoch.Load(), c.instanceTag, self)
	}
	return old, prev, reason
}

func (h *Hub) busAccept(ctx context.Context, c *busConn, p busPresence) error {
	p.ID, p.Role, p.Name, p.Since = c.ident.ID, c.ident.Role, c.ident.Name, time.Now().UTC()
	h.bus.mu.Lock()
	if c.replaced || c.ended {
		h.bus.mu.Unlock()
		return &rpc.Error{Code: bus.CodeStaleConnection, Message: "a newer connection took over"}
	}
	reuseEpoch := int64(0)
	if h.bus.current[c.ident.ID] == c {
		reuseEpoch = c.busEpoch.Load()
	}
	h.bus.mu.Unlock()
	epoch := reuseEpoch
	if epoch == 0 {
		var ok bool
		if epoch, ok = h.allocateBusEpoch(ctx, c.ident.ID); !ok {
			c.tokenRevoked.Store(true)
			c.close(bus.CloseRevoked, "its token was revoked")
			return &rpc.Error{Code: bus.CodeTokenRevoked, Message: "token was revoked or deleted"}
		}
	}
	if assistantwire.HotHandoverEnabled() && c.ident.Role == bus.RoleManager {
		if high, ok := h.syncBusWriterEpoch(ctx, c.ident.ID, p.writerEpoch, !p.probation && p.writerEpoch > 0); !ok {
			return &rpc.Error{Code: bus.CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", p.writerEpoch, high)}
		}
	}
	h.bus.mu.Lock()
	if c.replaced || c.ended {
		h.bus.mu.Unlock()
		return &rpc.Error{Code: bus.CodeStaleConnection, Message: "a newer connection took over"}
	}
	if p.component != nil {
		for _, prefix := range p.component.Prefixes {
			if owner := h.componentPrefixClaimedLocked(prefix); owner != "" && owner != c.ident.ID {
				h.bus.mu.Unlock()
				return &rpc.Error{Code: bus.CodeInvalidParams, Message: fmt.Sprintf("component prefix %q is already claimed", prefix)}
			}
		}
	}
	if assistantwire.HotHandoverEnabled() && p.writerEpoch > 0 {
		if ok, high := h.bus.handover.CheckWriterEpoch(c.ident.ID, p.writerEpoch); !ok {
			h.bus.mu.Unlock()
			return &rpc.Error{Code: bus.CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", p.writerEpoch, high)}
		}
	}
	if reuseEpoch == 0 && !p.probation && h.bus.current[c.ident.ID] == c {
		if cur := c.busEpoch.Load(); cur > 0 {
			epoch, reuseEpoch = cur, cur
		}
	}
	if p.probation {
		var curEpoch, oldProbEpoch int64
		if cur := h.bus.current[c.ident.ID]; cur != nil && !cur.replaced && !cur.ended {
			curEpoch = cur.presence.writerEpoch
		}
		oldProb := h.bus.probation[c.ident.ID]
		if oldProb != nil && oldProb != c && !oldProb.replaced && !oldProb.ended {
			oldProbEpoch = oldProb.presence.writerEpoch
		}
		if err := bus.ValidateProbationHello(p.writerEpoch, curEpoch, oldProbEpoch); err != nil {
			h.bus.mu.Unlock()
			return err
		}
		putEntry(&h.bus.probation, c.ident.ID, c)
		c.probation.Store(true)
		c.presence = p
		c.busEpoch.Store(epoch)
		c.fleetListEpoch.Store(new(byte))
		if oldProb != nil && oldProb != c {
			oldProb.replaced = true
		}
		h.bus.mu.Unlock()
		c.once.Do(func() { close(c.helloed) })
		if oldProb != nil && oldProb != c {
			oldProb.close(websocket.StatusNormalClosure, "replaced probation")
		}
		return nil
	}
	if assistantwire.HotHandoverEnabled() && p.writerEpoch > 0 {
		if ok, high := h.bus.handover.RecordWriterEpoch(c.ident.ID, p.writerEpoch); !ok {
			h.bus.mu.Unlock()
			return &rpc.Error{Code: bus.CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", p.writerEpoch, high)}
		}
	}
	if reuseEpoch == 0 {
		if ok, curHigh, curHolder := h.bus.epochs.CheckOrRecord(c.ident.ID, epoch, c.instanceTag); !ok {
			c.replaced = true
			h.bus.mu.Unlock()
			prev := epoch
			if prev == curHigh {
				prev = 0
			}
			reason := bus.FormatReplacedReason(curHigh, prev, curHolder, c.instanceTag != "" && c.instanceTag == curHolder)
			c.close(bus.CloseReplaced, reason)
			return &rpc.Error{Code: bus.CodeStaleConnection, Message: reason}
		}
	}
	if p.component != nil {
		for _, prefix := range p.component.Prefixes {
			putEntry(&h.bus.componentPrefixes, prefix, c.ident.ID)
		}
	}
	var staleProb *busConn
	if assistantwire.HotHandoverEnabled() && p.writerEpoch > 0 {
		if prob := h.bus.probation[c.ident.ID]; prob != nil && prob != c && p.writerEpoch >= prob.presence.writerEpoch {
			delete(h.bus.probation, c.ident.ID)
			prob.replaced = true
			prob.probation.Store(false)
			staleProb = prob
		}
	}
	old, prevPresence, closeReason := h.swapActiveBusConnLocked(c, p, epoch)
	h.bus.mu.Unlock()
	c.once.Do(func() { close(c.helloed) })
	if staleProb != nil {
		staleProb.close(bus.CloseReplaced, "superseded probation")
	}
	if old != nil && old != c {
		old.close(bus.CloseReplaced, closeReason)
	}
	if assistantwire.HotHandoverEnabled() && p.writerEpoch > 0 {
		h.bus.handover.AbortIfHigherEpoch(c.ident.ID, p.writerEpoch)
	}
	if p.component != nil {
		if old != c {
			h.busSeen(ctx, c.ident.ID, p.where())
		}
		return nil
	}
	if old == c {
		if p.Role == bus.RoleManager && !slices.Equal(disabledNodeModules(prevPresence.Features), disabledNodeModules(p.Features)) {
			go h.pushNodeFeatures(p.ID)
		}
		if prevPresence.Host != p.Host || prevPresence.MachineUID != p.MachineUID || prevPresence.OS != p.OS ||
			prevPresence.Arch != p.Arch || prevPresence.Deploy != p.Deploy || prevPresence.Version != p.Version {
			h.busSeen(ctx, c.ident.ID, p.where())
		} else if !prevPresence.sameStatus(p) {
			h.tellManagers()
		}
		return nil // a second handshake on the same connection
	}
	h.afterManagerConnected(ctx, c, p, prevPresence)
	return nil
}

func (h *Hub) afterManagerConnected(ctx context.Context, c *busConn, p, prevPresence busPresence) {
	if p.Role == bus.RoleManager && !slices.Equal(disabledNodeModules(prevPresence.Features), disabledNodeModules(p.Features)) {
		go h.pushNodeFeatures(p.ID)
	}
	h.busSlog().Info("bus: connected", slog.String("event", "connected"), slog.String("manager", p.ID), slog.String("host", p.Host), slog.String("os", p.OS), slog.String("arch", p.Arch), slog.String("version", p.Version))
	h.busSeen(ctx, c.ident.ID, p.where())
	h.busRosterChanged(ctx, c)
	if c.ident.ID == assistantwire.AssistantID {
		h.slot.ManagerArrived()
		go h.assistantConnected()
	} else {
		h.managerReconnected(c.ident.ID)
	}
	if c.ident.Role == bus.RoleManager {
		h.devicesConnected(c.ident.ID)
		if _, ok := h.mutesEvent(); !ok {
			go h.mutesRetry(c.ident.ID)
		}
		if _, ok := h.pinsEvent(); !ok {
			go h.pinsRetry(c.ident.ID)
		}
		if _, ok := h.deletedSessionsEvent(); !ok {
			go h.deletedSessionsRetry(c.ident.ID)
		}
	}
}

func (h *Hub) busProbation(c *busConn) bool {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	return h.bus.probation[c.ident.ID] == c && !c.replaced && !c.ended
}

func (h *Hub) dropProbationConn(id, reason string) {
	h.bus.mu.Lock()
	prob := h.bus.probation[id]
	if prob != nil {
		delete(h.bus.probation, id)
		prob.replaced = true
		prob.probation.Store(false)
	}
	cur := h.bus.current[id]
	h.bus.mu.Unlock()
	if prob != nil {
		prob.close(websocket.StatusNormalClosure, reason)
	}
	if reason == "handover hold timed out" && cur == nil {
		go func() {
			h.devicesGone(id)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			h.busSeen(ctx, id, nil)
			h.busRosterChanged(ctx, nil)
		}()
	}
}

func (h *Hub) handleManagerHandover(ctx context.Context, c *busConn, p assistantwire.ManagerHandover) (assistantwire.ManagerHandoverReply, error) {
	id := c.ident.ID
	return h.bus.handover.HandleRPC(id, p, func() bool { return h.busCurrent(c) }, func(epoch int64) (func(), error) {
		if high, ok := h.syncBusWriterEpoch(ctx, id, epoch, true); !ok {
			return nil, &rpc.Error{Code: bus.CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", epoch, high)}
		}
		var promoBusEpoch int64
		if h.busProbation(c) {
			var ok bool
			if promoBusEpoch, ok = h.allocateBusEpoch(ctx, id); !ok {
				c.tokenRevoked.Store(true)
				c.close(bus.CloseRevoked, "its token was revoked")
				return nil, &rpc.Error{Code: bus.CodeTokenRevoked, Message: "token was revoked or deleted"}
			}
		}
		h.bus.mu.Lock()
		var old, staleProb *busConn
		var prev busPresence
		var closeReason string
		promoted := false
		switch {
		case h.bus.probation[id] == c && !c.replaced && !c.ended:
			if promoBusEpoch <= 0 {
				promoBusEpoch = c.busEpoch.Load()
			}
			if ok, curHigh, curHolder := h.bus.epochs.CheckOrRecord(id, promoBusEpoch, c.instanceTag); !ok {
				delete(h.bus.probation, id)
				c.replaced = true
				c.probation.Store(false)
				h.bus.mu.Unlock()
				reason := bus.FormatReplacedReason(curHigh, promoBusEpoch, curHolder, c.instanceTag != "" && c.instanceTag == curHolder)
				c.close(bus.CloseReplaced, reason)
				return nil, &rpc.Error{Code: bus.CodeStaleConnection, Message: reason}
			}
			delete(h.bus.probation, id)
			c.probation.Store(false)
			c.presence.probation = false
			c.presence.writerEpoch = max(c.presence.writerEpoch, epoch)
			old, prev, closeReason = h.swapActiveBusConnLocked(c, c.presence, promoBusEpoch)
			promoted = true
		case h.bus.current[id] == c && !c.replaced && !c.ended:
			c.presence.writerEpoch = max(c.presence.writerEpoch, epoch)
			if prob := h.bus.probation[id]; prob != nil && prob != c {
				delete(h.bus.probation, id)
				prob.replaced = true
				prob.probation.Store(false)
				staleProb = prob
			}
		default:
			h.bus.mu.Unlock()
			return nil, &rpc.Error{Code: bus.CodeStaleConnection, Message: "stale handover confirmation"}
		}
		curPresence := c.presence
		h.bus.mu.Unlock()
		if old != nil && old != c {
			old.close(bus.CloseReplaced, cmp.Or(closeReason, "handover confirmed"))
		}
		if staleProb != nil {
			staleProb.close(bus.CloseReplaced, "handover confirmed")
		}
		if promoted {
			return func() { h.afterManagerConnected(ctx, c, curPresence, prev) }, nil
		}
		return nil, nil
	}, func(reason string) { h.dropProbationConn(id, reason) }, func(epoch int64) error {
		if high, ok := h.syncBusWriterEpoch(ctx, id, epoch, true); !ok {
			return &rpc.Error{Code: bus.CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", epoch, high)}
		}
		h.bus.mu.Lock()
		if cur := h.bus.current[id]; cur != nil && epoch > cur.presence.writerEpoch {
			cur.presence.writerEpoch = epoch
		}
		h.bus.mu.Unlock()
		return nil
	})
}

func (h *Hub) writeHandoverHoldErr(w http.ResponseWriter, r *http.Request, send bool, err error) {
	if retryAfter, canceled := bus.ClassifyHandoverHoldError(r.Context().Err(), err, send); canceled {
		w.WriteHeader(statusClientClosedRequest)
		return
	} else if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	if op, ok := w.(*clientOpWriter); send && ok {
		op.managerNotDispatched = true
	}
	writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
}

func (h *Hub) waitHandoverHoldTurnHTTP(w http.ResponseWriter, r *http.Request, id string, send bool) (func(), bool) {
	_, done, err := h.bus.handover.WaitTurn(r.Context(), id)
	if err != nil {
		h.writeHandoverHoldErr(w, r, send, err)
		return nil, false
	}
	return done, true
}

func (h *Hub) waitHandoverHoldHTTP(w http.ResponseWriter, r *http.Request, id string) bool {
	done, ok := h.waitHandoverHoldTurnHTTP(w, r, id, false)
	if done != nil {
		done()
	}
	return ok
}

func (h *Hub) requireBusConn(w http.ResponseWriter, r *http.Request, id string) bool {
	if !h.waitHandoverHoldHTTP(w, r, id) {
		return false
	}
	if h.busConnOf(id) == nil {
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		return false
	}
	return true
}

func (h *Hub) busAdd(c *busConn, beforeAuth uint64) (websocket.StatusCode, string) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if h.bus.stopping {
		return websocket.StatusGoingAway, "hub stopping"
	}
	// A token looked up just before rotation must not connect after the
	// rotation has already taken its snapshot of live connections.
	if h.bus.lastHangUp[c.ident.ID] > beforeAuth {
		return bus.CloseRevoked, "its token was replaced or revoked"
	}
	putEntry(&h.bus.live, c, struct{}{})
	return 0, ""
}

func (h *Hub) busEnded(c *busConn) {
	h.bus.mu.Lock()
	delete(h.bus.live, c)
	c.ended = true
	current := h.bus.current[c.ident.ID] == c
	if current && c.ident.Role != bus.RoleComponent {
		h.extLost.lost(c.ident.ID, time.Now()) // as it goes off the bus: its extensions may still call (extensions_proof.go)
	}
	if current {
		delete(h.bus.current, c.ident.ID)
	}
	if h.bus.probation[c.ident.ID] == c {
		delete(h.bus.probation, c.ident.ID)
	}
	features := c.presence.Features
	h.bus.mu.Unlock()
	if current && c.ident.Role == bus.RoleManager && len(disabledNodeModules(features)) != 0 {
		go h.pushNodeFeatures(c.ident.ID)
	}
	// Each of its connections, a replaced one too: a token its manager dropped while this one went could not be told.
	if c.ident.Role != bus.RoleComponent {
		h.dropLeftManager(c.ident.ID)
	}
	h.forgetDevicesSentConn(c)
	h.retireRelays(c.ident.ID, c) // its idle relay streams (extensions_relays.go)
	if current {
		h.busSlog().Info("bus: disconnected", slog.String("event", "disconnected"), slog.String("manager", c.ident.ID))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if c.ident.Role == bus.RoleComponent {
			h.busSeen(ctx, c.ident.ID, nil)
			return
		}
		if h.bus.handover.IsHolding(c.ident.ID) {
			return
		}
		h.countsViewEnded(c) // the apps hear that its view stopped (counts_view.go); they keep the one they have
		if c.ident.Role == bus.RoleManager {
			go h.devicesGone(c.ident.ID) // its machines (devices_reports.go)
		}
		h.busSeen(ctx, c.ident.ID, nil)
		h.busRosterChanged(ctx, nil)
	}
}

func (h *Hub) busCurrent(c *busConn) bool {
	return h.busConnOf(c.ident.ID) == c
}

// busConnOf is identity id's current connection, nil while it has none.
func (h *Hub) busConnOf(id string) *busConn {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[id]
	if c != nil && c.replaced {
		return nil
	}
	return c
}

// busRoster is who is connected now, by id.
func (h *Hub) busRoster() []busPresence {
	h.bus.mu.Lock()
	out := make([]busPresence, 0, len(h.bus.current))
	for _, c := range h.bus.current {
		out = append(out, c.presence)
	}
	h.bus.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// busManagersList returns the managers the hub has tokens for, and which of them are connected.
// Store errors are returned rather than substituted with an empty roster.
func (h *Hub) busManagersList(ctx context.Context) ([]busManagerBrief, error) {
	out := []busManagerBrief{}
	s := h.busStore()
	if s == nil {
		return out, nil
	}
	list, err := h.busIdentities(ctx, s)
	if err != nil {
		h.logf("bus: identities: %v", err)
		return nil, err
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	for _, b := range list {
		if b.Role != bus.RoleManager {
			continue
		}
		out = append(out, busManagerBrief{ID: b.ID, Name: b.Name, Role: b.Role, Online: h.bus.current[b.ID] != nil})
	}
	return out, nil
}

// busManagers are the managers the hub has tokens for, and which of them are connected.
func (h *Hub) busManagers(ctx context.Context) []busManagerBrief {
	list, err := h.busManagersList(ctx)
	if err != nil {
		return []busManagerBrief{}
	}
	return list
}

// busRosterChanged publishes a numbered roster to every connection except the one receiving its hello.
func (h *Hub) busRosterChanged(ctx context.Context, except *busConn) {
	gen := h.bus.rosterGen.Add(1) // before the list: the list of a later change sees every change before it
	h.forgetIdentities()          // and it is read afresh
	list, err := h.busManagersList(ctx)
	if err != nil {
		return
	}
	h.bus.mu.Lock()
	var to []*busConn
	for _, c := range h.bus.current {
		if c != except && c.ident.Role != bus.RoleComponent {
			to = append(to, c)
		}
	}
	h.bus.mu.Unlock()
	for _, c := range to {
		c.sendRoster(gen, list)
	}
}

// sendRoster coalesces pending generations without blocking the bus reader on a slow manager.
func (c *busConn) sendRoster(gen uint64, list []busManagerBrief) {
	c.roster.Send(c.ctx, gen, list, c.peer.NotifyContext)
}

// callBus supplies a default deadline for ordinary manager calls.
func (h *Hub) callBus(ctx context.Context, id, method string, params, out any) error {
	return h.callBusDetail(ctx, id, method, params, out, "")
}

func (h *Hub) callBusDetail(ctx context.Context, id, method string, params, out any, detail string) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, busCallTimeout)
		defer cancel()
	}
	return h.callBusAsIsDetail(ctx, id, method, params, out, detail)
}

// callBusAsIs preserves caller-owned deadlines, including unbounded human waits.
func (h *Hub) callBusAsIs(ctx context.Context, id, method string, params, out any) error {
	return h.callBusAsIsDetail(ctx, id, method, params, out, "")
}

func (h *Hub) callBusAsIsDetail(ctx context.Context, id, method string, params, out any, detail string) error {
	if method != assistantwire.MethodManagerHandoverAbort {
		_, release, err := h.bus.handover.WaitTurn(ctx, id)
		if err != nil {
			return err
		}
		defer release()
		ctx = rpc.WithAfterDispatched(ctx, release)
	}
	c := h.busConnOf(id)
	if c == nil {
		return fmt.Errorf("%s: %w", id, errBusOffline)
	}
	return c.callWithFrameDetail(ctx, method, params, out, detail)
}

// Call uses this exact connection and the caller's deadline.
func (c *busConn) Call(ctx context.Context, method string, params, out any) error {
	return c.callWithFrameDetail(ctx, method, params, out, "")
}

func (c *busConn) callWithFrameDetail(ctx context.Context, method string, params, out any, detail string) error {
	if params == nil {
		params = map[string]any{}
	}
	ctx = rpc.WithTraceIfUnset(ctx, causaltrace.TraceparentOf(ctx))
	ctx = rpc.WithLineageIfUnset(ctx, rpc.LineageID(causaltrace.LineageOf(ctx)))
	err := c.peer.CallWithFrameDetail(ctx, method, params, out, detail)
	if wrapped := bus.WrapBusCallError(ctx, c.ident.ID, method, err, c.peer.Cancels[method] || method == devicewire.MethodCall, errBusDropped, errBusOffline); wrapped != err {
		return fmt.Errorf("%s: %w", c.ident.ID, wrapped)
	}
	return err
}

// notifyBus sends service id a one-way event on its current connection.
func (h *Hub) notifyBus(id, event string, params any) error {
	return h.notifyBusContext(context.Background(), id, event, params)
}

// notifyBusContext bounds waiting for the writer on the current connection.
func (h *Hub) notifyBusContext(ctx context.Context, id, event string, params any) error {
	c := h.busConnOf(id)
	if c == nil {
		return fmt.Errorf("%s: %w", id, errBusOffline)
	}
	return c.peer.NotifyContext(ctx, event, params)
}

// busHangUp cuts live and pre-handshake connections along with their relays.
func (h *Hub) busHangUp(id string, code websocket.StatusCode, reason string) {
	defer h.cutRelays(id, "")
	h.bus.mu.Lock()
	h.bus.hangUpSeq++
	putEntry(&h.bus.lastHangUp, id, h.bus.hangUpSeq)
	delete(h.bus.probation, id)
	var cut []*busConn
	for c := range h.bus.live {
		if c.ident.ID == id {
			c.replaced, cut = true, append(cut, c)
			if h.bus.current[id] == c && c.ident.Role != bus.RoleComponent {
				h.extLost.lost(id, time.Now())
			}
		}
	}
	h.bus.mu.Unlock()
	_ = h.bus.handover.Abort(id, 0)
	for _, c := range cut {
		c.close(code, reason)
	}
}

// stopBus refuses new connections and returns the open ones, for the shutdown to close (stopWebSockets).
func (h *Hub) stopBus() []*busConn {
	h.bus.handover.Close()
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	h.bus.stopping = true
	return slices.AppendSeq(make([]*busConn, 0, len(h.bus.live)), maps.Keys(h.bus.live))
}

// busSeen serializes the latest presence per manager across quiesce and reconnects.
func (h *Hub) busSeen(ctx context.Context, id string, where *db.BusIdentity) {
	if s := h.managerStore(); s != nil {
		h.bus.seen.Record(ctx, id, where, h.quiesce.beginOrDefer, h.quiesce.end, s.SeeBusIdentity, h.logf)
	}
	h.managersChanged()
}

func (h *Hub) resumeBusSeen() {
	if s := h.managerStore(); s != nil {
		h.bus.seen.Resume(h.nodeWorkers.Go, h.quiesce.beginOrDefer, h.quiesce.end, s.SeeBusIdentity, h.logf)
	}
}

// busStore persists manager identities. A hub without one refuses bus connections.
type busStore interface {
	SaveBusIdentity(ctx context.Context, b db.BusIdentity, tokenHash string) error
	BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error)
	BusIdentities(ctx context.Context) ([]db.BusIdentity, error)
	DeleteBusIdentity(ctx context.Context, id string) (bool, error)
}

var _ busStore = (*db.DB)(nil)

func (h *Hub) busStore() busStore {
	if h.bus.idents != nil {
		return h.bus.idents
	}
	s, _ := h.store.(busStore)
	return s
}

// createBusToken rotates the secret while preserving the roster name and disconnecting the old token.
func (h *Hub) createBusToken(ctx context.Context, id, name string) (string, error) {
	s := h.busStore()
	if s == nil {
		return "", errors.New("no database")
	}
	if !busManagerID.MatchString(id) {
		return "", fmt.Errorf("bad manager id %q", id)
	}
	tok := busTokenPrefix + randomHex(24)
	name = clip(strings.TrimSpace(name), 80)
	if ms, ok := s.(managerStore); ok {
		// The name the user gave it stays (the hub makes the assistant a new token every start: managers.go).
		if b, err := ms.BusIdentityByID(ctx, id); err == nil && b != nil {
			name = cmp.Or(b.Name, name)
		}
	}
	ident := db.BusIdentity{ID: id, Role: bus.RoleManager, Name: name}
	if err := s.SaveBusIdentity(ctx, ident, hashToken(tok)); err != nil {
		return "", err
	}
	h.ownersChanged() // the roster kept (ownership.go) has it now
	h.busHangUp(id, bus.CloseRevoked, "its token was replaced")
	return tok, nil
}

// revokeBusToken removes identity id and hangs up its connections. False: there was none.
func (h *Hub) revokeBusToken(ctx context.Context, id string) (bool, error) {
	s := h.busStore()
	if s == nil {
		return false, errors.New("no database")
	}
	ok, err := s.DeleteBusIdentity(ctx, id)
	if err != nil {
		return false, err
	}
	if c := h.busConnOf(id); c != nil {
		c.tokenRevoked.Store(true)
	}
	h.todoAnswers.forgetManager(id)
	h.ownersChanged()      // the roster kept (ownership.go) no longer has it
	h.extRoster.forget(id) // not in the roster any more, from now on (extensions_proof.go)
	h.releaseComponentPrefixes(id)
	h.busHangUp(id, bus.CloseRevoked, "its token was revoked")
	return ok, nil
}

// busIdentity distinguishes an unknown token from a failed fresh lookup.
func (h *Hub) busIdentity(ctx context.Context, tok string) (db.BusIdentity, bool, error) {
	if !strings.HasPrefix(tok, busTokenPrefix) {
		return db.BusIdentity{}, false, nil
	}
	s := h.busStore()
	if s == nil {
		return db.BusIdentity{}, false, errors.New("no database")
	}
	b, err := s.BusIdentityByHash(ctx, hashToken(tok))
	if err != nil || b == nil {
		return db.BusIdentity{}, false, err
	}
	return *b, true, nil
}

// Stream large bodies on a second connection so uploads cannot stall bus pings or unrelated RPCs (#6574).

const (
	bodyStreamMin  = 1 << 20
	busCallTimeout = 2 * time.Minute
)

func (h *Hub) callHTTP(ctx context.Context, id string, req assistantwire.HTTPRequest, res *assistantwire.HTTPResponse) error {
	return h.callBufferedHTTP(ctx, id, "", req, nil, res)
}

type managerHTTPConnectionKey struct{}

type managerHTTPConnection struct {
	conn       *busConn
	bodyStream bool
}

func withManagerHTTPConnection(r *http.Request, target managerHTTPConnection) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), managerHTTPConnectionKey{}, target))
}

func (h *Hub) callBufferedHTTP(ctx context.Context, id, route string, req assistantwire.HTTPRequest, blocks *inlineRelayBody, res *assistantwire.HTTPResponse) error {
	size := len(req.Body)
	if blocks != nil {
		size = blocks.size
	}
	caller, stream := h.httpCaller(ctx, id, size >= bodyStreamMin)
	if _, pinned := ctx.Value(managerHTTPConnectionKey{}).(managerHTTPConnection); !pinned {
		caller = h.managerCaller(id) // ordinary buffered calls get the default per-attempt timeout
	}
	if stream {
		chunks := slices.Chunk(req.Body, bus.BodyChunk)
		if blocks != nil {
			chunks = blocks.chunks
		}
		err := h.streamHTTP(ctx, id, caller, req, res, int64(size), func(ctx context.Context, c *websocket.Conn) bool {
			return bus.WriteBodyChunks(ctx, c, chunks)
		}, nil)
		code := bus.BodyRefusalCode(err)
		if code == "" {
			return err
		}
		h.logBodyRefusal(id, req, code)
	}
	return h.callHTTPEnvelope(ctx, caller, route, encodedHTTPBody(req, blocks), res, true)
}

func (h *Hub) httpCaller(ctx context.Context, id string, large bool) (buswire.Caller, bool) {
	if target, ok := ctx.Value(managerHTTPConnectionKey{}).(managerHTTPConnection); ok {
		return target.conn, large && target.bodyStream
	}
	return managerBusCaller{id: id, call: h.callBusAsIs}, large && h.managerCan(id, assistantwire.CapabilityHTTPBodyStream)
}

func (h *Hub) logBodyRefusal(id string, req assistantwire.HTTPRequest, code string) {
	h.busSlog().Warn("bus: body stream turned down, sent inline", slog.String("event", "body_stream_refused"), slog.String("manager", id), slog.String("method", req.Method), slog.String("path", loggedPath(req.Path)), slog.String("code", code))
}

// managerCan: manager id's current connection named capability in its manager.hello.
func (h *Hub) managerCan(id, capability string) bool {
	return h.busWithCapability(id, capability) != nil
}

func (h *Hub) busWithCapability(id, capability string) *busConn {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if c := h.bus.current[id]; c != nil && slices.Contains(c.presence.Capabilities, capability) {
		return c
	}
	return nil
}

// streamHTTP joins the pump before its caller can release or rewind the body.
func (h *Hub) streamHTTP(ctx context.Context, id string, caller buswire.Caller, req assistantwire.HTTPRequest, res *assistantwire.HTTPResponse, size int64, pump func(context.Context, *websocket.Conn) bool, interrupt func()) error {
	rid, taken, drop := h.offerRelay(relayFor{manager: id})
	defer drop()
	pctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	var completed bool
	go func() {
		defer close(done)
		select {
		case <-pctx.Done():
		case t := <-taken:
			defer close(t.done)
			completed = pump(pctx, t.conn)
		}
	}()
	req.Body = nil
	req.BodyStream = &assistantwire.BodyStream{ID: rid, Size: size}
	err := caller.Call(ctx, assistantwire.MethodHTTPStreamed, req, res)
	stop()
	if interrupt != nil && bus.BodyRefusalCode(err) == "" {
		interrupt()
	}
	<-done
	if !completed {
		if err == nil {
			err = fmt.Errorf("manager answered before request body completion: %w", errBusDropped)
		}
		if errors.Is(err, errBusDropped) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return rpc.NotSent(err) // the manager executes only after a normal body close
		}
	}
	return err
}

var relayChunks = sync.Pool{New: func() any { return new([bus.BodyChunk]byte) }}

// Limit the disk occupied by concurrent one-shot replay bodies (each is also route-limited).
var relaySpools = make(chan struct{}, 16)

func (h *Hub) relayUpload(ctx context.Context, caller buswire.Caller, id string, req assistantwire.HTTPRequest, res *assistantwire.HTTPResponse, w http.ResponseWriter, r *http.Request) (callErr, bodyErr error) {
	u := bus.NewRelayUpload(http.MaxBytesReader(w, r.Body, relayLimit(r)), r.GetBody, r.ContentLength)
	if !u.CanReopen() {
		select {
		case relaySpools <- struct{}{}:
			defer func() { <-relaySpools }()
		case <-ctx.Done():
			return rpc.NotSent(ctx.Err()), nil
		}
	}
	defer func() {
		u.Close()
		if u.UsedMemorySpool() {
			h.logf("bus: [%s] upload replay used memory because temporary storage was unavailable", id)
		}
	}()
	var once sync.Once
	interrupt := func() {
		if u.Reading() {
			once.Do(func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()); _ = r.Body.Close() })
		}
	}
	defer bus.OnCancel(ctx, interrupt)()
	callCtx, cancelCall := context.WithCancelCause(ctx)
	defer cancelCall(nil)
	timer := time.AfterFunc(busCallTimeout, func() { cancelCall(context.DeadlineExceeded) })
	defer timer.Stop()
	budget := relayHTTPTimeout(r.Pattern)
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline)
	}
	err := h.streamHTTP(callCtx, id, caller, req, res, u.Size(), func(pctx context.Context, c *websocket.Conn) bool {
		if !timer.Stop() {
			_ = c.CloseNow()
			return false
		}
		chunk := relayChunks.Get().(*[bus.BodyChunk]byte)
		defer relayChunks.Put(chunk)
		completed := u.Pump(pctx, c, timer, budget, chunk[:], openRelaySpool)
		if u.ReadErr() != nil {
			cancelCall(u.ReadErr())
		} else if !completed {
			timer.Reset(budget)
		}
		return completed
	}, interrupt)
	if u.ReadErr() != nil {
		return nil, u.ReadErr()
	}
	code := bus.BodyRefusalCode(err)
	if code == "" {
		if errors.Is(err, context.Canceled) && context.Cause(callCtx) == context.DeadlineExceeded {
			if errors.Is(err, rpc.ErrNotSent) {
				return rpc.NotSent(context.DeadlineExceeded), nil
			}
			return context.DeadlineExceeded, nil
		}
		return err, nil
	}
	timer.Stop()
	u.SetReading(true)
	if ctx.Err() != nil {
		u.SetReading(false)
		return rpc.NotSent(ctx.Err()), nil
	}
	body, err := u.Replay(ctx, w, relayLimit(r), readRelayBytes)
	u.SetReading(false)
	if err != nil {
		return nil, err
	}
	h.logBodyRefusal(id, req, code)
	req.Body = body
	defer memtrim.AfterLarge(len(body))
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, relayHTTPTimeout(r.Pattern))
		defer cancel()
	}
	return h.callHTTPEnvelope(ctx, caller, r.Pattern, encodedHTTPBody(req, nil), res, false), nil
}
