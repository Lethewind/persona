package extmgr

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/egress"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
)

// An installed extension's program runs in a sandbox, reaching out only through the hub's egress proxy and only to the
// hosts of permissions.network (docs/extensions/extensions.md "Sandbox").
// Whether it does: the owner's choice for that extension, otherwise on unless its
// official catalog currently verifies with the final allowlisted key. Legacy
// nonofficial pins and trusted-market configuration never confer an exemption.
// Extensions installed before sandbox support keep their recorded choices.

// sandboxProbe is what this machine can do (tests replace it).
var sandboxProbe = sandbox.Probe

// extensionSandboxKey is the hub setting with the owner's choices.
const extensionSandboxKey = "extension_sandbox"

// officialMarketKeys contains only the final official catalog key id (not a secret).
var officialMarketKeys = []string{"3cce0f471911a1cf"}

type sandboxSettings struct {
	// Seeded: the extensions installed before sandboxes were recorded off, once.
	Seeded bool `json:"seeded"`
	// On is the owner's choice per extension; one not in it follows the default.
	On map[string]bool `json:"on,omitempty"`
}

// extensionSandboxes is the hub's side: the choices, the proxy.
type extensionSandboxes struct {
	mu       sync.Mutex
	save     sync.Mutex // one write of the settings at a time, of the newest (saveSandboxes)
	settings sandboxSettings
	// allow are the hosts the owner allowed, by extension storage key (extension_egress_allow.go).
	allow    map[string][]AllowedHost
	proxy    *egress.Proxy
	proxyErr error
	once     sync.Once
	// noDefault: nothing is sandboxed unless switched on (the package's tests, whose test programs live outside their
	// packages).
	noDefault bool
}

// SandboxView is an installed extension's sandbox as the apps and the admin UI show it.
type SandboxView struct {
	// Enabled: isolation is required. When unavailable, startup is refused (Active false, Why says why).
	Enabled bool `json:"enabled"`
	// Default is what it would be without the owner's choice; Chosen whether there is one.
	Default bool   `json:"default"`
	Chosen  bool   `json:"chosen"`
	Active  bool   `json:"active"`
	Why     string `json:"why,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// Trusted: it came from a trusted market.
	Trusted bool          `json:"trusted,omitempty"`
	Egress  egress.Counts `json:"egress"`
	// OwnerAllowed are the hosts the owner allowed it in the admin UI (#5697).
	OwnerAllowed []AllowedHost `json:"owner_allowed,omitempty"`
}

type sandboxState struct {
	SandboxView
	applies bool
}

// loadSandboxes reads the owner's choices; the first time, the installed extensions are recorded off: they keep
// running as they did before there were sandboxes.
func (ps *extensions) loadSandboxes(ctx context.Context) {
	if ps.h == nil || ps.h.store == nil {
		return
	}
	ps.loadEgressAllow(ctx)
	sb := &ps.sandboxes
	sb.mu.Lock()
	defer sb.mu.Unlock()
	if _, err := ps.h.store.Setting(ctx, extensionSandboxKey, &sb.settings); err != nil {
		ps.logf("extensions: sandbox settings: %v", err)
		return
	}
	if sb.settings.Seeded {
		return
	}
	if sb.settings.On == nil {
		sb.settings.On = map[string]bool{}
	}
	for _, p := range ps.reg.List() {
		if p.Record.Source == extension.SourceInstalled && sandboxApplies(p) {
			if _, ok := sb.settings.On[p.Record.StorageKey()]; !ok {
				sb.settings.On[p.Record.StorageKey()] = false
				ps.logf("extension %s: installed before sandboxes, keeps running without one (personad extension sandbox %s on)", p.Record.ID, p.Record.ID)
			}
		}
	}
	sb.settings.Seeded = true
	if err := ps.h.store.PutSetting(ctx, extensionSandboxKey, sb.settings); err != nil {
		ps.logf("extensions: sandbox settings: %v", err)
	}
}

func sandboxApplies(p *extension.Extension) bool {
	return p != nil && p.Record.UsesPublicRuntime() && p.Record.Remote == nil && p.Manifest.Runtime != nil
}

// sandboxOf is whether p runs in a sandbox, and why.
func (ps *extensions) sandboxOf(ctx context.Context, p *extension.Extension) sandboxState {
	if p != nil && p.Manifest.Runtime.IsDeno() {
		st := sandboxState{applies: true, SandboxView: SandboxView{Enabled: true, Default: true}}
		development, err := sandbox.SourceDevelopmentResources(selfExecutable())
		st.Active = err == nil
		if development {
			st.Detail = "DEVELOPMENT_ONLY_RESOURCE_FALLBACK: " + i18n.T(ps.h.contextLang(ctx), "extension-source.development_resources")
		}
		if err != nil {
			st.Why = i18n.T(ps.h.contextLang(ctx), "extension-status.sandbox_unavailable")
			st.Detail = err.Error()
		}
		if px := ps.sandboxes.proxyIfStarted(); px != nil {
			st.Egress = px.Stats(p.Record.ID)
		}
		st.OwnerAllowed = ps.ownerHosts(p.Record.StorageKey())
		return st
	}
	if !sandboxApplies(p) {
		return sandboxState{}
	}
	st := sandboxState{applies: true}
	st.Trusted = p.Record.Source == extension.SourceBuiltin || ps.fromTrustedMarket(ctx, p)
	st.Default = !st.Trusted && !ps.sandboxes.noDefault
	ps.sandboxes.mu.Lock()
	on, chosen := ps.sandboxes.settings.On[p.Record.StorageKey()]
	ps.sandboxes.mu.Unlock()
	st.Enabled, st.Chosen = st.Default, chosen
	if chosen {
		st.Enabled = on
	}
	if st.Enabled {
		sup := sandboxProbe()
		st.Active = sup.Available()
		if !st.Active {
			l := ps.h.contextLang(ctx)
			_, detail := i18n.ExtensionFailureText(l, sup.Why, "extension-status.sandbox_unavailable")
			st.Detail = detail
			st.Why = i18n.T(l, "hub-extension_sandbox.start_blocked", i18n.Args{"why": i18n.ExtensionStatusText(l, sup.Why)})
		}
	}
	if px := ps.sandboxes.proxyIfStarted(); px != nil {
		st.Egress = px.Stats(p.Record.ID)
	}
	st.OwnerAllowed = ps.ownerHosts(p.Record.StorageKey())
	return st
}

// fromTrustedMarket: p was installed from a market whose signing key the hub trusts.
func (ps *extensions) fromTrustedMarket(ctx context.Context, p *extension.Extension) bool {
	if p.Record.MarketKey == "" || !slices.Contains(officialMarketKeys, keyIDOf(p.Record.MarketKey)) {
		return false
	}
	return ps.h != nil && ps.h.verifiedProvenance(ctx, p.Record) == extension.OfficialSigned()
}

func (sb *extensionSandboxes) proxyIfStarted() *egress.Proxy {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return sb.proxy
}

// egress is the hub's egress proxy, started the first time an extension needs it.
func (ps *extensions) egress() (*egress.Proxy, error) {
	sb := &ps.sandboxes
	sb.once.Do(func() {
		hubAddr := "127.0.0.1:18660" // only a manager-less caller (tests); a manager always resolves it below
		if ps.h != nil {
			// The same single entry hubURL() hands the extension: the hub beside a child manager, or this manager's
			// own relay for a service/external one. There is no listen-derived fallback here: a hub.json copied into
			// a separate service's directory does not mean its loopback has the hub. The relay is an http loopback
			// origin even when Options.HubURL is https on another host/port; egress dials that origin directly.
			hub, err := ps.hubURL()
			if err == nil {
				var u *url.URL
				u, err = url.Parse(hub)
				if err == nil && u.Scheme == "http" && u.Host != "" {
					hubAddr = u.Host
				} else {
					err = errors.New("the hub's API entry is not an http origin with a host")
				}
			}
			if err != nil {
				sb.mu.Lock()
				sb.proxyErr = err
				sb.mu.Unlock()
				return
			}
		}
		px := &egress.Proxy{HubAddr: hubAddr, Logf: ps.logf}
		if ps.h != nil && ps.h.cfg != nil {
			px.DoH = func() string { return strings.TrimSpace(ps.h.cfg.ExtensionEgress.DoH) }
		}
		if ps.stats != nil { // the admin UI's counts (extension_metrics.go)
			stats := ps.stats
			px.OnDecision = func(ext, _ string, allowed bool) {
				name := "egress.denied"
				if allowed {
					name = "egress.allowed"
				}
				stats.of(ext).Count(name, 1)
			}
		}
		err := px.Start()
		sb.mu.Lock()
		if err == nil {
			sb.proxy = px
		}
		sb.proxyErr = err
		sb.mu.Unlock()
	})
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return sb.proxy, sb.proxyErr
}

// settingsTargets are the addresses extension id's settings name now that its granted permissions.network lets it
// reach ("config:<field>", #5906). Only what the user saved: an extension cannot write its own configuration.
func (ps *extensions) settingsTargets(id string) []egress.Target {
	p := ps.reg.Get(id)
	if p == nil {
		return nil
	}
	granted := extension.Permissions{Network: p.Record.Granted.Network}
	if len(granted.ConfiguredNetworks()) == 0 {
		return nil
	}
	return extension.ConfiguredTargets(&extension.Manifest{Permissions: granted}, ps.reg.Config(p))
}

// settingsMoved: extension id's settings changed; a running program reaches the address they name now, and no longer
// the one before (its restart registers anew too).
func (ps *extensions) settingsMoved(id string) {
	ps.sandboxes.mu.Lock()
	px := ps.sandboxes.proxy
	ps.sandboxes.mu.Unlock()
	if px != nil {
		px.SetTargets(id, ps.settingsTargets(id))
	}
}

// forgetEgress: p's program stopped for good this run (switched off, upgraded, removed); a new start registers anew.
func (ps *extensions) forgetEgress(id string) {
	if px := ps.sandboxes.proxyIfStarted(); px != nil {
		px.Unregister(id)
	}
}

// forgetSandbox drops the owner's choice for an extension no longer installed: installed again, it starts from the
// default.
func (ps *extensions) forgetSandbox(ctx context.Context, id string) {
	if id != "" && ps.root != "" {
		_ = os.RemoveAll(filepath.Join(ps.root, "run", id)) // its sockets
	}
	sb := &ps.sandboxes
	sb.save.Lock()
	sb.mu.Lock()
	_, ok := sb.settings.On[id]
	var out sandboxSettings
	hasStore := ok && ps.h != nil && ps.h.store != nil
	if ok {
		delete(sb.settings.On, id)
		if hasStore {
			out = sb.settings
			out.On = maps.Clone(sb.settings.On)
		}
	}
	sb.mu.Unlock()
	if hasStore {
		if err := ps.h.store.PutSetting(ctx, extensionSandboxKey, out); err != nil {
			ps.logf("extensions: sandbox settings: %v", err)
		}
	}
	sb.save.Unlock()
	ps.forgetOwnerHosts(ctx, id)
	ps.forgetEventGrants(ctx, id)
}

// setSandbox records the owner's choice (nil: back to the default) and restarts it.
func (ps *extensions) setSandbox(ctx context.Context, p *extension.Extension, on *bool, who string) error {
	if p.Manifest.Runtime.IsDeno() && on != nil && !*on {
		return i18n.Err("extension-source.isolation_required")
	}
	if !sandboxApplies(p) {
		return i18n.Err("hub-extension_sandbox.not_applicable")
	}
	if ps.h == nil || ps.h.store == nil {
		return i18n.Err("hub-extension_sandbox.no_database")
	}
	key := p.Record.StorageKey()
	sb := &ps.sandboxes
	sb.save.Lock()
	sb.mu.Lock()
	candidate := sb.settings
	candidate.On = maps.Clone(sb.settings.On)
	if candidate.On == nil {
		candidate.On = map[string]bool{}
	}
	if on == nil {
		delete(candidate.On, key)
	} else {
		candidate.On[key] = *on
	}
	candidate.Seeded = true
	out := candidate
	out.On = maps.Clone(candidate.On)
	sb.mu.Unlock()
	if err := ps.h.store.PutSetting(ctx, extensionSandboxKey, out); err != nil {
		sb.save.Unlock()
		return err
	}
	sb.mu.Lock()
	sb.settings = candidate
	sb.mu.Unlock()
	sb.save.Unlock()
	st := ps.sandboxOf(ctx, p)
	ps.reg.Audit(ctx, p.Record.ID, "sandbox", who, map[string]any{"enabled": st.Enabled, "chosen": st.Chosen})
	ps.logf("extension %s: sandbox %v (by %s)", p.Record.ID, st.Enabled, who)
	ps.apply(ps.runtimeContext(ctx), p.Record.ID)
	return nil
}

// confine puts the sandbox and the egress proxy around s, the way p's program runs: in a sandbox, its HTTP socket
// moves to its run directory, the hub's API is HubHost through the proxy, and the program runs inside; with a sandbox
// on but unavailable on this machine, startup is refused before any program or proxy is started.
func (ps *extensions) confine(ctx context.Context, p *extension.Extension, hp *hubExtension, s *host.Spec) error {
	if p.Manifest.Runtime.IsDeno() {
		return ps.confineSource(ctx, p, s)
	}
	st := ps.sandboxOf(ctx, p)
	if !st.applies || !st.Enabled {
		return nil
	}
	if !st.Active {
		return errors.New(st.Why)
	}
	px, err := ps.egress()
	if err != nil {
		return err
	}
	id := p.Record.ID
	g := p.Record.Granted
	// The addresses its settings name are read at each start (and again when the settings change: settingsTargets).
	ruleNow := func() egress.Rule {
		return egress.Rule{Hosts: slices.Clone(g.Network), Hub: g.FullHub() || len(g.Hub) > 0, Targets: ps.settingsTargets(id),
			Owner: ps.ownerTargets(p.Record.StorageKey())}
	}

	run := filepath.Join(ps.root, "run", p.Record.StorageKey())
	// An agent runtime (permissions.agent_runtimes) reaches this machine's node through a socket of its own that leads
	// to the node's runtime.sock and nowhere else (#5413): the node's is in the home directory, which the sandbox hides.
	runtimeSock, proxySock := "", ""
	if g.AgentRuntimes {
		runtimeSock = filepath.Join(run, "runtime.sock")
	}
	if runtime.GOOS != "darwin" { // Linux's way out of the sandbox; macOS's is loopback TCP
		proxySock = filepath.Join(run, "proxy.sock")
	}
	// The manager binds these as the program starts, which cannot go on without them.
	for _, sock := range []string{runtimeSock, proxySock} {
		if err := checkSocketPath(sock); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		return err
	}
	if s.HTTP {
		sock := filepath.Join(run, "http.sock")
		hp.socket, s.Socket = sock, sock
		s.Env = setEnv(s.Env, "PERSONA_PLUGIN_SOCKET", sock)
	}
	if runtimeSock != "" {
		s.Env = identity.Environment(s.Env, "PERSONA_RUNTIME_SOCKET="+runtimeSock)
	}
	hubURL := "http://" + egress.HubHost
	s.Env = identity.Environment(s.Env, "PERSONA_HUB_URL="+hubURL)
	// A permitted loopback address in its settings is LocalHost in the sandbox (`127.0.0.1` there is the sandbox
	// itself, #13540).
	s.Env = setEnv(s.Env, "PERSONA_PLUGIN_CONFIG", string(extension.SandboxConfig(p.Manifest, ps.reg.Config(p), ruleNow())))
	if start := s.StartEnv; start != nil {
		s.StartEnv = func() []string { return identity.Environment(start(), "PERSONA_HUB_URL="+hubURL) }
	}
	if initf := s.Init; initf != nil {
		s.Init = func(ctx context.Context) (extension.InitializeParams, error) {
			params, err := initf(ctx)
			if params.Hub.URL != "" {
				params.Hub.URL = hubURL
			}
			params.Config = extension.SandboxConfig(p.Manifest, params.Config, ruleNow())
			return params, err
		}
	}
	limits := p.Manifest.Runtime.Resources.Limits()
	sup := sandboxProbe()
	pkg, data := p.Dir, ps.reg.DataDir(id)
	tools := ""
	if len(ps.reg.Tools(id, p.Record.Version)) > 0 {
		tools = ps.reg.ToolsDir(id)
	}
	s.Wrap = func(command string, args []string) (string, []string, []string, error) {
		proxyURL := px.Register(id, ruleNow())
		if runtimeSock != "" {
			if err := px.RelayUnix(id, runtimeSock, nodeRuntimeSocket()); err != nil {
				return "", nil, nil, err
			}
		}
		plan := sandbox.Plan{ID: id, Command: command, Args: args, Pkg: pkg, Data: data, Run: run, Tools: tools,
			MemoryMB: limits.MemoryMB, CPUPercent: limits.CPUPercent, OOMScoreAdj: s.OOMScoreAdj, Scope: sup.Scope, Env: os.Environ()}
		if runtime.GOOS == "darwin" {
			plan.ProxyURL = proxyURL
			// Checked again at every start, so a path changed since (a link moved, a folder made writable) is caught.
			grants, err := ps.sandboxGrants(p.Record.ID, p.Record.StorageKey())
			if err != nil {
				return "", nil, nil, err
			}
			plan.Grants = grants
			name, a, env := sandbox.Darwin(plan)
			return name, a, env, nil
		}
		plan.ProxySocket, plan.Self = proxySock, selfExecutable()
		if err := px.ListenUnix(id, plan.ProxySocket); err != nil {
			return "", nil, nil, err
		}
		name, a, env := sandbox.Linux(sup.Bwrap, plan)
		return name, a, env, nil
	}
	return nil
}

// reusedToolReachable is sandbox.ToolReachable (tests replace it).
var reusedToolReachable = sandbox.ToolReachable

// reusedToolsUsable is nil when the machine programs a version of id reuses (manifest.tools) are still there and, with
// inLinuxSandbox, still run in its sandbox; else the owner's words for the first that does not
// (extension.Registry.CheckReusedTools). Install decided to reuse them and a start does not decide again, so a program
// gone since, or one the sandbox cannot see (a reuse recorded before the hub checked that, #31218), would otherwise
// fail inside the program with "node: No such file or directory". Recovering is installing again (uninstall keeping
// the data), which puts the extension's own copy in place of one the sandbox cannot run.
func (ps *extensions) reusedToolsUsable(id, version string, inLinuxSandbox bool) error {
	var reachable func(string) error
	if inLinuxSandbox {
		reachable = reusedToolReachable
	}
	return ps.reg.CheckReusedTools(id, version, reachable)
}

// nodeRuntimeSocket is where agent runtimes reach this machine's node (node.RuntimeSocketPath); tests replace it.
var nodeRuntimeSocket = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "runtime.sock")
}

// setEnv replaces the value of an existing environment key.
func setEnv(env []string, name, value string) []string {
	out := slices.Clone(env)
	for i, kv := range out {
		k, _, _ := strings.Cut(kv, "=")
		if k == name {
			out[i] = k + "=" + value
		}
	}
	return out
}

// sandboxRoutes: the owner turns an extension's sandbox on or off (this machine's master token, or the admin UI).
func (h *Manager) sandboxRoutes(api *http.ServeMux) {
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/sandbox", func(w http.ResponseWriter, r *http.Request) {
		if !h.fromThisMachine(r) {
			writeErrCode(w, http.StatusForbidden, "this_machine_only", i18n.Err("hub-extension_sandbox.owner_only"))
			return
		}
		h.putSandbox(w, r, actorOr(r, "personad extension"))
	})
}

func (h *Manager) putSandbox(w http.ResponseWriter, r *http.Request, who string) {
	ps := h.extensions
	var p *extension.Extension
	if ps != nil {
		p = ps.reg.Snapshot(r.PathValue("id"))
	}
	if p == nil {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("no such extension"))
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"` // null: back to the default
	}
	if !readExtensionJSON(w, r, &in) {
		return
	}
	if err := ps.setSandbox(r.Context(), p, in.Enabled, who); err != nil {
		writeErrCode(w, http.StatusConflict, "no_sandbox", err)
		return
	}
	d, ok := ps.detailSnapshot(r.Context(), p.Record.ID)
	if !ok {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("no such extension"))
		return
	}
	writeJSON(w, detailOut(r, d))
}
