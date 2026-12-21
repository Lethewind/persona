package hub

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/netip"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The hub admin UI (docs/operations/admin.md): /admin and /api/v1/admin/, signed in with the administrator's password, reachable
// only from admin.access. Outside that scope neither exists: page paths fall through to the web client and API paths
// to the app's API, exactly as on a hub without an admin UI.

// processStart is when this personad started (the overview's uptime).
var processStart = time.Now()

// adminState is the admin UI's live state; hub.json's "admin" and "name" are read into it on first use and changed
// through it (the rest of the hub reads h.cfg, which never changes while it runs).
type adminState struct {
	once sync.Once
	mu   sync.Mutex
	file AdminConfig  // hub.json's "admin"
	env  *AdminConfig // PERSONA_ADMIN_ACCESS / PERSONA_ADMIN_CIDRS, nil when unset
	name *string      // hub.json's "name" once the admin UI changed or reloaded it; nil: h.cfg.Name
	bad  string       // why the configured scope was refused (it then acts as loopback)

	// core is the converged httpauth component (auth/setup/scope/books/handlers), built once and bound to h.
	coreOnce sync.Once
	core     *httpauth.Admin
	dr       httpauth.DRRuntime

	setup          *setupCode  // the first-run setup code (admin_setupcode.go), nil when none is live
	failures       authLimiter // failed sign-ins per source
	publicFailures authLimiter // failed sign-ins from outside the LAN, all together
	doctorMu       sync.Mutex

	ifCache       []ifacePrefix
	ifCached      time.Time
	gatewayLogged time.Time
	// apiGatewayLogged: when plaintext API traffic from the container's gateway was last said to be refused (gate.go).
	apiGatewayLogged time.Time

	// Seams for tests.
	prefixes  func() []ifacePrefix
	container func() bool
	gateways  func() []netip.Addr
	restart   func()
	now       func() time.Time
}

// adminScope is the effective admin.access with its networks parsed.
type adminScope struct {
	access  string
	cidrs   []netip.Prefix
	trusted []netip.Prefix // security.trusted_cidrs (lan, any)
	fromEnv bool
}

func (h *Hub) adminInit() {
	h.admin.once.Do(func() {
		h.admin.mu.Lock()
		defer h.admin.mu.Unlock()
		h.admin.file = h.cfg.Admin
		h.admin.env = adminEnv()
	})
}

func (h *Hub) adminScope() adminScope {
	h.adminInit()
	h.admin.mu.Lock()
	cfg, fromEnv := h.admin.file, false
	if h.admin.env != nil {
		cfg, fromEnv = *h.admin.env, true
	}
	h.admin.mu.Unlock()
	scope, err := scopeFrom(cfg)
	scope.fromEnv = fromEnv
	if err != nil {
		// A scope that cannot be read must not open anything up: only this machine.
		h.admin.mu.Lock()
		if h.admin.bad != err.Error() {
			h.admin.bad = err.Error()
			h.logf("admin: %v; the admin UI is limited to this machine until it is fixed", err)
		}
		h.admin.mu.Unlock()
		return adminScope{access: accessLoopback, fromEnv: fromEnv}
	}
	scope.trusted, _ = parseCIDRs(h.cfg.Security.TrustedCIDRs)
	return scope
}

func scopeFrom(cfg AdminConfig) (adminScope, error) {
	access := strings.TrimSpace(cfg.Access)
	if !validAccess(access) {
		return adminScope{}, errors.New("admin.access " + `"` + access + `"` + " is not loopback, lan, cidrs or any")
	}
	if access == "" {
		access = accessLAN
	}
	cidrs, err := parseCIDRs(cfg.CIDRs)
	if err != nil {
		return adminScope{}, errors.New("admin.cidrs: " + err.Error())
	}
	return adminScope{access: access, cidrs: cidrs}, nil
}

func (h *Hub) adminNow() time.Time {
	if h.admin.now != nil {
		return h.admin.now()
	}
	return time.Now()
}

// adminRoutes puts the admin API on mux and returns the handler for every other path: the web client, with /admin
// in front of it for sources in scope. api is the app's API, where admin requests from outside the scope go.
func (h *Hub) adminRoutes(mux *http.ServeMux, api, web http.Handler) http.Handler {
	open := http.NewServeMux()   // before signing in
	closed := http.NewServeMux() // signed in
	h.adminAuthRoutes(open, closed)
	h.adminHubRoutes(closed)
	h.adminMachineRoutes(closed)
	h.adminLinkSwitchRoutes(closed)   // relayed to the computer's manager (link_switch.go)
	h.adminUsageRoutesRelayed(closed) // the usage sources page, the manager's (devices_routes.go, #2595)
	h.adminDeviceRoutes(closed)
	h.adminPasswordLoginRoutes(closed)
	h.adminOwnerRoutes(closed)
	h.adminShareRoutes(closed)
	h.adminArtifactRoutes(closed)
	h.adminNetworkRoutes(closed)
	h.adminExtensionRoutes(closed)
	// Hub mesh (docs/archive/operations/plan-hub-mesh.md 2.7): /peers and /routes, from the mesh's own file.
	h.registerPeerAdmin(closed)
	h.adminDRRoutes(closed)
	h.peerCLIRoutes(open) // personad hub pair --peer, personad hub peer … (peer_admin.go)
	h.peerTokenRoutes(open)
	signedIn := jsonRouteErrors(closed)
	mux.Handle("/api/v1/admin/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasForwardingHeaders(r) {
			http.NotFound(w, r)
			return
		}
		if !h.adminInScope(r) {
			api.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// A password must not cross the internet in the clear, whichever scope let the source in.
		if r.TLS == nil && h.sourceOf(r) == sourcePublic {
			writeErrCode(w, http.StatusForbidden, "tls_required", errors.New("the admin UI needs TLS from outside the LAN"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if h.drQuarantined() && !httpauth.AllowedAdminWriteDuringDR(r.URL.Path) {
				writeErrCode(w, http.StatusServiceUnavailable, h.admin.dr.ErrorCode(), errors.New("hub is in DR quarantine safe mode"))
				return
			}
			if code, err := adminWriteCheck(r); err != nil {
				writeErrCode(w, http.StatusForbidden, code, err)
				return
			}
			// The admin pages write settings and trusts: a snapshot must not see
			// them, and the write is repeated after the update.
			if !h.quiesce.begin() {
				writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-selfupdate.err_quiesced"))
				return
			}
			defer h.quiesce.end()
		}
		if _, pattern := open.Handler(r); pattern != "" {
			open.ServeHTTP(w, r)
			return
		}
		s, ok := h.adminSession(w, r)
		if !ok {
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Persona-CSRF")), []byte(s.CSRF)) != 1 {
			writeErrCode(w, http.StatusForbidden, "csrf", errors.New("missing or stale X-Persona-CSRF"))
			return
		}
		signedIn.ServeHTTP(w, r)
	}))
	page := h.adminPage(filepath.Join(h.cfg.dir, "web"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !adminPath(r.URL.Path) {
			web.ServeHTTP(w, r)
			return
		}
		if hasForwardingHeaders(r) {
			http.NotFound(w, r)
			return
		}
		if !h.adminInScope(r) {
			// What a hub without an admin UI answers for a path it does not have: the web client's own page.
			r2 := r.Clone(r.Context())
			r2.URL.Path, r2.URL.RawPath = "/", ""
			web.ServeHTTP(w, r2)
			return
		}
		page.ServeHTTP(w, r)
	})
}

// adminPath is /admin or anything under it, in any letter case (a case-insensitive file system would serve
// /ADMIN/index.html from the web directory otherwise).
func adminPath(p string) bool {
	p = strings.ToLower(path.Clean("/" + p))
	return p == "/admin" || strings.HasPrefix(p, "/admin/")
}

// adminWriteCheck refuses writes a browser would only send for another site: JSON only (a cross-site form cannot
// send it without a preflight, which nothing here answers; a plugin upload is application/octet-stream, which needs
// one too), same-origin fetch metadata, an Origin of this host.
func adminWriteCheck(r *http.Request) (string, error) {
	p := path.Clean(r.URL.Path)
	upload := r.Method == http.MethodPost && (p == adminUploadPath || p == legacyAdminUploadPath)
	return httpauth.WriteCheck(r, upload)
}

// adminPage serves web/admin/ (the admin UI's own page, built from web/admin/index.html): files under it as they are,
// every other path below /admin its index.html (client-side routes).
func (h *Hub) adminPage(dir string) http.Handler {
	embedded, _ := fs.Sub(webDist, "webdist")
	return httpauth.AdminPage(dir, embedded)
}

// readAdminJSON decodes a small JSON body into v (an empty body is {}).
var readAdminJSON = apierr.ReadAdminJSON

// supervised is whether something restarts the hub when it exits: systemd (INVOCATION_ID), a container's restart
// policy, or PERSONA_SUPERVISED=1 for anything else that does.
func (h *Hub) supervised() bool {
	return identity.HasServiceSupervisor() || h.adminContainer()
}

// restartHub ends this process the way systemctl stop / docker stop would (SIGTERM: a clean shutdown); systemd's
// Restart=always or the container's restart policy starts it again.
func (h *Hub) restartHub() {
	if h.admin.restart != nil {
		h.admin.restart()
		return
	}
	h.logf("admin: restart requested from the admin UI")
	osproc.TerminateSelf()
}
func (h *Hub) adminCore() *httpauth.Admin {
	h.adminInit()
	h.admin.coreOnce.Do(func() {
		h.admin.core = httpauth.New(h.adminDeps())
	})
	return h.admin.core
}

// adminDeps builds the component dependency surface. The seam closures read h.admin fields at call time so the
// existing test overrides (h.admin.prefixes/container/gateways/now) keep working even when assigned after construction.
func (h *Hub) adminDeps() httpauth.Deps {
	d := httpauth.Deps{
		Dir:       h.cfg.dir,
		Listen:    h.cfg.Listen,
		Token:     h.cfg.Token,
		Version:   func() string { return h.version },
		HubName:   h.hubName,
		HubID:     h.hubID,
		PublicURL: h.cfg.PublicURL,
		Public: func() httpauth.PublicView {
			return httpauth.PublicView{
				TLSListen:     h.cfg.Public.TLSListen,
				Advertise:     h.cfg.Public.Advertise,
				AdvertiseIPv6: h.cfg.Public.AdvertiseIPv6,
				AdvertiseLAN:  h.cfg.Public.AdvertiseLAN,
			}
		},
		Security: func() httpauth.SecurityView {
			return httpauth.SecurityView{
				TrustedCIDRs:          h.cfg.Security.TrustedCIDRs,
				AllowPublicPlaintext:  h.cfg.Security.AllowPublicPlaintext,
				PlaintextLoopbackOnly: h.cfg.Security.PlaintextLoopbackOnly,
				PrivateNetworkOnly:    h.cfg.Security.PrivateNetworkOnly,
				AuthFailures:          h.cfg.Security.AuthFailures,
				AuthWindowSeconds:     h.cfg.Security.AuthWindowSeconds,
				AuthBlockSeconds:      h.cfg.Security.AuthBlockSeconds,
				AuthMaxSources:        h.cfg.Security.AuthMaxSources,
			}
		},
		File:       func() httpauth.AdminConfig { h.admin.mu.Lock(); defer h.admin.mu.Unlock(); return h.admin.file },
		Env:        func() *httpauth.AdminConfig { h.admin.mu.Lock(); defer h.admin.mu.Unlock(); return h.admin.env },
		FirstSetup: func() string { return h.cfg.Admin.FirstSetup },
		Now: func() time.Time {
			if h.admin.now != nil {
				return h.admin.now()
			}
			return time.Now()
		},
		Logf:        h.logf,
		RequestLang: h.requestLang,
		PendingRestart: func(l i18n.Lang) httpauth.RestartView {
			r := h.pendingRestart(l)
			return httpauth.RestartView{Required: r.Required, Reasons: r.Reasons}
		},
		Prefixes: func() []httpauth.InterfacePrefix {
			if h.admin.prefixes != nil {
				ps := h.admin.prefixes()
				out := make([]httpauth.InterfacePrefix, len(ps))
				for i, p := range ps {
					out[i] = httpauth.InterfacePrefix{Prefix: p.prefix, VPN: p.vpn}
				}
				return out
			}
			return httpauth.LocalInterfacePrefixes()
		},
		Container: func() bool {
			if h.admin.container != nil {
				return h.admin.container()
			}
			return httpauth.InContainer()
		},
		Gateways: func() []netip.Addr {
			if h.admin.gateways != nil {
				return h.admin.gateways()
			}
			if !httpauth.InContainer() {
				return nil
			}
			return httpauth.CachedContainerGateways()
		},
		RemoteIP:   func(r *http.Request) netip.Addr { return remoteIP(r) },
		FromPublic: fromPublicProxy,
		LogGateway: func(ip netip.Addr) {
			h.logf("admin: %s is this container's gateway (port mapping hides the real source): not let into the admin UI as LAN; "+
				"see docs/operations/admin.md for Docker Desktop / OrbStack", ip)
		},
		Scope: func() httpauth.AdminScope { return h.adminScopeHTTP() },
		AdminStore: func() (httpauth.AdminStore, bool) {
			s, ok := h.store.(httpauth.AdminStore)
			return s, ok && h.store != nil
		},
		DeviceStore: func() (httpauth.DeviceTokenStore, bool) {
			s, ok := h.store.(httpauth.DeviceTokenStore)
			return s, ok && h.store != nil
		},
		OwnerBindings: func() (httpauth.OwnerBindingStore, bool) {
			s, ok := h.store.(httpauth.OwnerBindingStore)
			return s, ok && h.store != nil
		},
		OwnerAuto: func() (httpauth.OwnerAutoStore, bool) {
			s, ok := h.store.(httpauth.OwnerAutoStore)
			return s, ok && h.store != nil
		},
		Reload: h.adminReload,
		Disk: func() (*httpauth.DiskConfigView, error) {
			cfg, err := h.diskConfig()
			if err != nil || cfg == nil {
				return nil, err
			}
			return &httpauth.DiskConfigView{
				PublicURL: cfg.PublicURL,
				Public: httpauth.PublicView{
					TLSListen:     cfg.Public.TLSListen,
					Advertise:     cfg.Public.Advertise,
					AdvertiseIPv6: cfg.Public.AdvertiseIPv6,
					AdvertiseLAN:  cfg.Public.AdvertiseLAN,
				},
			}, nil
		},
		TLSPin:  h.tlsPin,
		TLSPins: h.tlsPins,
		Endpoints: func() []httpauth.EndpointView {
			eps := h.endpointList()
			out := make([]httpauth.EndpointView, len(eps))
			for i, e := range eps {
				out[i] = httpauth.EndpointView{URL: e.URL, Kind: e.Kind, Port: e.Port, Scheme: e.Scheme, SeenAt: e.SeenAt}
			}
			return out
		},
		ApplyFileAccess: func(access string, cidrs []string) {
			h.admin.mu.Lock()
			defer h.admin.mu.Unlock()
			h.admin.file.Access = access
			if access == "cidrs" {
				h.admin.file.CIDRs = cidrs
			}
		},
		Machines: h.machineDeps(),
	}
	return d
}

func (h *Hub) machineDeps() httpauth.MachineDeps {
	return httpauth.MachineDeps{
		DiskMachines: func() ([]httpauth.MachineEntry, bool) {
			cfg, err := h.diskConfig()
			if err != nil || cfg == nil {
				return nil, false
			}
			return machineEntriesHTTP(cfg.Machines), true
		},
		MachineList: h.machineList,
		LocalMachine: func(id string) *httpauth.MachineDetail {
			m := h.localMachine(id)
			if m == nil {
				return nil
			}
			return &httpauth.MachineDetail{Address: m.cfg.Address, Proxy: m.cfg.Proxy, Derived: m.derived, Paths: h.pathInfos(m)}
		},
		KnownEntries: func() []httpauth.MachineEntry { return machineEntriesHTTP(h.knownEntries()) },
		KnownEntry: func(id string) *httpauth.MachineEntry {
			mc := h.knownEntry(id)
			if mc == nil {
				return nil
			}
			e := machineEntryHTTP(*mc)
			return &e
		},
		MachineByID: func(id string) *httpauth.MachineDetail {
			m := h.machineByID(id)
			if m == nil {
				return nil
			}
			return &httpauth.MachineDetail{Address: m.cfg.Address, Proxy: m.cfg.Proxy, Derived: m.derived, Paths: h.pathInfos(m)}
		},
		KeptBy:       h.keptBy,
		LinkPairable: h.linkPairable,
		PendingRestart: func(l i18n.Lang) httpauth.RestartView {
			r := h.pendingRestart(l)
			return httpauth.RestartView{Required: r.Required, Reasons: r.Reasons}
		},
		RequestLang: h.requestLang,

		AddOwnedLocalMachine: func(ctx context.Context, mc *httpauth.MachineConfigView, manager string, raw json.RawMessage) error {
			if len(raw) > 0 {
				// Exact original semantics: decode the full local config object and override only
				// ID/Name/Kind/Icon from the request's top-level fields (`local := *in.Config; …`).
				full := &MachineConfig{}
				if err := json.Unmarshal(raw, full); err != nil {
					return err
				}
				full.ID, full.Name, full.Kind, full.Icon = mc.ID, mc.Name, mc.Kind, mc.Icon
				return h.addOwnedLocalMachine(ctx, full, manager)
			}
			return h.addOwnedLocalMachine(ctx, machineConfigFromHTTP(mc), manager)
		},
		AddSSHMachine: func(ctx context.Context, mc *httpauth.MachineConfigView, actor string) (string, error) {
			cfg := machineConfigFromHTTP(mc)
			err := h.addSSHMachine(ctx, cfg, actor)
			return cfg.ID, err
		},
		AddMachine: func(ctx context.Context, mc *httpauth.MachineConfigView, by string) error {
			return h.addMachine(machineConfigFromHTTP(mc), by)
		},
		RenameMachine: h.renameMachine,
		ServeRemove:   h.serveMachineRemove,
		TestSSH:       h.testMachineSSH,
		PairConnector: h.pairConnector,
		NewPairCode: func(ctx context.Context, machine string) (httpauth.PairInfo, error) {
			p, err := h.newPairCode(ctx, machine)
			if err != nil {
				return httpauth.PairInfo{}, err
			}
			return httpauth.PairInfo{Token: p.Token, ExpiresAt: p.ExpiresAt, URL: p.URL, FP: p.FP, PairURL: p.PairURL}, nil
		},
		EditKept:     h.editKeptMachine,
		KeeperErr:    keeperErr,
		RefuseAdd:    func(status int, code string, err error) error { return refuseAdd(status, code, err) },
		WriteAddErr:  writeAddMachineErr,
		MachineAudit: h.machineAudit,
		Reconnect: func(id string) {
			if m := h.localMachine(id); m != nil {
				m.reconnect()
			}
		},
		IsMachineRevoked: h.isMachineRevoked,

		MemberRefuses: h.memberRefuses,
		IsMember:      h.isMember,
		CenterID:      h.centerID,
		HubNameOf:     h.hubNameOf,
		ShortID:       shortID,

		Revoked:         h.revoked,
		SendRevocations: h.sendRevocations,
		NewlyReachable: func(old, v any) []string {
			var ov *meshView
			if v != nil {
				ov = v.(*meshView)
			}
			return newlyReachable(nil, ov)
		},
		MeshView: func() any { return h.meshView() },
	}
}

func (h *Hub) drQuarantined() bool { return h != nil && h.admin.dr.Quarantined() }
func (h *Hub) drSelfFenced() bool  { return h != nil && h.admin.dr.SelfFenced() }
func (h *Hub) drInstance() string  { return h.admin.dr.Instance() }

func (h *Hub) loadDRStartup(ctx context.Context) { h.admin.dr.LoadStartup(ctx, h.store, h.logf) }

func (h *Hub) drCenterInstance() string {
	if h.isCenter() {
		return h.drInstance()
	}
	center := h.centerID()
	if rec := h.recordOf(center); rec != nil && rec.Instance != "" {
		return rec.Instance
	}
	return h.admin.dr.KnownInstance(center)
}

func (h *Hub) enterDRSelfFence(ctx context.Context, localTerm, observedTerm int64, observedFrom, reason string) {
	if !h.admin.dr.EnterSelfFence(ctx, h.store, localTerm, observedTerm, observedFrom, reason, h.logf) {
		return
	}
	h.peerComponent().FencePeerLinks()
	h.forceAssistantUpdated()
	h.devicesConfigChanged()
	h.dropAppConnections("dr_self_fenced")
	h.fleetRegroup()
}

func (h *Hub) checkDRPeerHello(peerHubID string, hello federation.Hello) error {
	if h.drSelfFenced() {
		return federation.ErrDRSelfFenced
	}
	if res := federation.EvaluateDRFence(h.hubID(), h.drInstance(), h.group(), false, peerHubID, string(hello.Center), hello.Term, hello.Instance); res.Action() == federation.DRFenceSelfFence {
		h.enterDRSelfFence(context.Background(), res.LocalTerm(), res.ObservedTerm(), res.ObservedFrom(), res.Reason())
		return federation.ErrDRSelfFenced
	}
	return nil
}

func (h *Hub) applyDRPeerHello(l *federation.Link) error {
	if h.drSelfFenced() {
		return federation.ErrDRSelfFenced
	}
	if l == nil {
		return nil
	}
	if l.Info.Center != "" && l.Info.Instance != "" {
		h.admin.dr.RememberInstance(string(l.Info.Center), l.Info.Instance)
	}
	res := federation.EvaluateDRFence(h.hubID(), h.drInstance(), h.group(), h.drSelfFenced(), l.HubID, string(l.Info.Center), l.Info.Term, l.Info.Instance)
	switch res.Action() {
	case federation.DRFenceSelfFence:
		h.enterDRSelfFence(context.Background(), res.LocalTerm(), res.ObservedTerm(), res.ObservedFrom(), res.Reason())
		return federation.ErrDRSelfFenced
	case federation.DRFenceDemote, federation.DRFenceAdopt:
		h.adoptPeerGroupInstance(l, meshGroup{Center: string(l.Info.Center), Term: l.Info.Term}, l.Info.Instance, "peer hello from "+shortID(l.HubID))
	}
	return nil
}

func (h *Hub) drHandlerDeps() httpauth.DRHandlerDeps {
	var dir, dbURL string
	var externalMgr bool
	if h.cfg != nil {
		dir, dbURL, externalMgr = h.cfg.dir, h.cfg.DatabaseURL, h.cfg.Assistant.External
	}
	return httpauth.DRHandlerDeps{
		Runtime: &h.admin.dr, Store: h.store, Dir: dir, HubDatabaseURL: dbURL, ExternalManager: externalMgr, Logf: h.logf,
		OnUnquarantine: func() {
			h.forceAssistantUpdated()
			h.devicesConfigChanged()
			h.fleetRegroup()
			h.peerComponent().ResumePeerDialers()
			h.meshTouch()
		},
	}
}

func (h *Hub) adminDRRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/admin/dr/status", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeDRStatus(w, r, h.drHandlerDeps())
	})
	mux.HandleFunc("GET /api/v1/admin/dr/uncertain", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeDRUncertainList(w, r, h.drHandlerDeps())
	})
	mux.HandleFunc("POST /api/v1/admin/dr/uncertain/{seq}/resolve", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeDRUncertainResolve(w, r, h.drHandlerDeps())
	})
	mux.HandleFunc("POST /api/v1/admin/dr/unquarantine", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeDRUnquarantine(w, r, h.drHandlerDeps())
	})
}

func (h *Hub) adminTLSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/admin/tls/status", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeTLSStatus(w, r, h.tlsHandlerDeps())
	})
	mux.HandleFunc("POST /api/v1/admin/tls/rotate", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeTLSRotate(w, r, h.tlsHandlerDeps())
	})
}

func (h *Hub) adminNodeRevokeCLIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/admin/nodes/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeMachineRevoke(w, r, h.machineRevokeDeps(), "cli", "cli")
	})
	mux.HandleFunc("POST /api/v1/admin/nodes/{id}/unrevoke", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeMachineUnrevoke(w, r, h.machineRevokeDeps(), "cli", "cli")
	})
	mux.HandleFunc("GET /api/v1/admin/nodes/revoked", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeMachineRevokedList(w, r, h.machineRevokeDeps())
	})
}

// adminScopeHTTP converts the root effective scope (lowercase fields) to the httpauth alias shape.
func (h *Hub) adminScopeHTTP() httpauth.AdminScope {
	s := h.adminScope()
	return httpauth.AdminScope{Access: s.access, CIDRs: s.cidrs, Trusted: s.trusted, FromEnv: s.fromEnv}
}

func machineEntriesHTTP(in []MachineConfig) []httpauth.MachineEntry {
	out := make([]httpauth.MachineEntry, 0, len(in))
	for _, m := range in {
		out = append(out, machineEntryHTTP(m))
	}
	return out
}

func machineEntryHTTP(m MachineConfig) httpauth.MachineEntry {
	return httpauth.MachineEntry{
		ID: m.ID, Name: m.Name, Kind: m.Kind, Icon: m.Icon, SSHHost: m.SSHHost,
		TailcatAddr: m.TailcatAddr, Address: m.Address, Proxy: m.Proxy,
	}
}

// machineConfigFromHTTP rebuilds the root MachineConfig. When the handler captured the full local "config" object,
// its raw JSON is decoded first so every field is preserved; the handler's ID/Name/Kind/Icon overrides win, matching
// the original inline copy.
func machineConfigFromHTTP(mc *httpauth.MachineConfigView) *MachineConfig {
	cfg := &MachineConfig{}
	if mc != nil {
		cfg.ID, cfg.Name, cfg.Kind, cfg.Icon = mc.ID, mc.Name, mc.Kind, mc.Icon
		cfg.SSHHost = mc.SSHHost
		if mc.Address != "" {
			cfg.Address = mc.Address
		}
		if mc.Proxy != "" {
			cfg.Proxy = mc.Proxy
		}
	}
	return cfg
}
