package node

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A machine's node drives a set of terminal hosts side by side (#2576, proto/enginehosts.go): any of herdr (the
// default, as every node did before), herdr-core (the Herdr desktop app), orca (the Orca desktop app) and paseo (a
// runtime, not a terminal), or none — with one of them the default, where pane-less operations (new sessions,
// continuing one, renaming a space) go. The user picks them per machine in the app; the hub stores them and tells
// the node with engine.use when it connects and when they change (docs/protocol/protocol.md "Engines"). Only the hosts in the
// set are registered, and each runs isolated from the others: refreshes in parallel, each watcher refreshing only its
// own host (placement.go, herdrevents.go), so one host that is slow or down does not hold up another.

type engineLog = func(string, ...any)

type engineDriver struct {
	newHost func(engineLog) host.Host
	probe   func(*Node, context.Context) proto.Engine
	watch   func(*Node, context.Context)
}

type engineRegistry map[string]engineDriver

func (drivers engineRegistry) host(kind string, logf engineLog) host.Host {
	if driver, builtin := drivers[kind]; builtin {
		if driver.newHost != nil {
			return driver.newHost(logf)
		}
		return nil
	}
	extra, _ := extraEngines()
	return extra.Open(kind, logf)
}

func (drivers engineRegistry) hosts(choice proto.EngineChoice, logf engineLog) []host.Host {
	var hosts []host.Host
	for _, kind := range choice.Hosts {
		if current := drivers.host(kind, logf); current != nil {
			hosts = append(hosts, current)
		}
	}
	return hosts
}

func (drivers engineRegistry) optional(kind string) bool {
	_, builtin := drivers[kind]
	return !builtin
}

func (drivers engineRegistry) checkAvailable(kinds ...string) error {
	for _, kind := range kinds {
		if !drivers.optional(kind) {
			continue
		}
		extra, on := extraEngines()
		if !on {
			return fmt.Errorf("engine %q is unavailable: module engines-extra is disabled", kind)
		}
		if !extra.Has(kind) {
			return fmt.Errorf("engine %q is unavailable: no driver registered", kind)
		}
	}
	return nil
}

// engineState is the engine in use and the change stream watching it.
type engineState struct {
	mu   sync.Mutex
	name string              // the single engine closest to set ("" until engine.use: herdr)
	set  *proto.EngineChoice // the hosts and the default host; nil: the set name stands for (tests set only name)
	base context.Context     // Serve's context, nil before it
	stop context.CancelFunc  // ends the current engine's watcher
	// watch is the current watchers' context (a child of base, ended by stop), nil while not serving; hostStop ends
	// one host's watcher alone, so a module switch can take a host out or bring it back without restarting the
	// others' streams (syncExtraEngineHosts).
	watch    context.Context
	hostStop map[string]context.CancelFunc

	use   sync.Mutex    // one engine.use at a time, applied whole (the last one to arrive wins)
	ready chan struct{} // closed once the hub said which engine (configured)
	once  sync.Once

	// botmux: whether botmux's sessions are listed next to the engine's (useBotmux); nil until the hub said, or
	// listed sessions without saying. botmuxSaid is the same "not nil", read without the lock (botmuxPending).
	botmux     *bool
	botmuxSaid atomic.Bool
	// botmuxOwner is the BotMux Owner Union ID the hub handed (setBotmuxOwner), "" for none.
	botmuxOwner proto.BotmuxOwnerUnionID
}

// configWait is how long a new connection waits for the hub to say which engine before it starts on herdr: a hub
// that stores a choice sends engine.use first; one without a choice (or an old hub) lists sessions, which counts too.
var configWait = 3 * time.Second

func (n *Node) readyCh() chan struct{} {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	if n.eng.ready == nil {
		n.eng.ready = make(chan struct{})
	}
	return n.eng.ready
}

// configured: the engine is settled (engine.use, or the hub listing sessions without it): polling may start.
func (n *Node) configured() {
	ch := n.readyCh()
	n.eng.once.Do(func() { close(ch) })
}

// startWhenConfigured starts polling and the engine's change stream once the engine is settled, or after configWait:
// a node never polls or watches herdr on a machine whose engine is herdr-core, not even for the first seconds.
func (n *Node) startWhenConfigured(ctx context.Context) {
	select {
	case <-n.readyCh():
	case <-time.After(configWait):
	case <-ctx.Done():
		return
	}
	go n.herdrAtStart(ctx)
	go n.pollAgents(ctx)
	go n.watchCodexCards(ctx)
	go n.sweepFits(ctx) // a terminal an earlier run left at a phone's size gets its size back (terminal_fit.go)
	n.watchEngine(ctx)
}

// engineHosts are the hosts of a single engine (the set it stands for, engineHostsFor).
func engineHosts(engine string, logf engineLog) []host.Host {
	return engineHostsFor(proto.EngineHostsOf(engine), logf)
}

func engineHostsFor(choice proto.EngineChoice, logf engineLog) []host.Host {
	return engineDrivers.hosts(choice, logf)
}

// defaultHostKind is the default host of a single engine: the engine itself, except for the combined engine, whose
// full-capability host is classic herdr.
func defaultHostKind(engine string) string { return proto.EngineHostsOf(engine).Default }

// engine is the single engine closest to the set in use (node.info's engine, user-facing names).
func (n *Node) engine() string {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	return n.engineLocked()
}

func (n *Node) engineLocked() string {
	if n.eng.set != nil {
		return proto.LegacyEngine(*n.eng.set)
	}
	return cmp.Or(n.eng.name, proto.EngineHerdr)
}

// engineChoice is the set in use: what engine.use said, herdr alone before it.
func (n *Node) engineChoice() proto.EngineChoice {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	return n.engineChoiceLocked()
}

func (n *Node) engineChoiceLocked() proto.EngineChoice {
	if n.eng.set != nil {
		return *n.eng.set
	}
	return proto.EngineHostsOf(n.engineLocked())
}

// hostEnabled: the set in use holds the host (or runtime engine) kind.
func (n *Node) hostEnabled(kind string) bool { return slices.Contains(n.engineChoice().Hosts, kind) }

// defaultKind is the default host of the set in use: where pane-less operations go; "" when the set is empty.
func (n *Node) defaultKind() string { return n.engineChoice().Default }

// noEngineRefusal is why nothing can start on a machine that enables no terminal engine (the empty set); the hub words
// it by its reason (apierr's engineMissingWords, #17057).
func noEngineRefusal() error {
	return refusal(engineMissing, i18n.T(i18n.Default, "rpc-errors.engine_none"), map[string]any{"reason": engineNone})
}

// watchEngine starts watching the engine in use for as long as ctx lasts (Serve); engine.use moves it to the new one.
func (n *Node) watchEngine(ctx context.Context) {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	n.eng.base = ctx
	n.startWatchLocked()
}

// startWatchLocked ends the current engine's change stream and starts the one of the engine in use: herdr's own
// (watchHerdr, as before engines), or the stream of a host that pushes changes (watchHost). n.eng.mu is held.
func (n *Node) startWatchLocked() {
	if n.eng.stop != nil {
		n.eng.stop()
		n.eng.stop = nil
	}
	n.eng.watch, n.eng.hostStop = nil, nil
	if n.eng.base == nil {
		return // not serving (tests drive the node without Serve)
	}
	ctx, cancel := context.WithCancel(n.eng.base)
	n.eng.stop = cancel
	n.eng.watch, n.eng.hostStop = ctx, map[string]context.CancelFunc{}
	// Each registered watcher gets its own stream: herdr's pane-aware subscription, every other host's whole-host
	// stream (watchHost). The combined engine starts both; one host's events never refresh the other host.
	for _, h := range n.hosts.All() {
		n.startHostWatchLocked(h)
	}
}

// startHostWatchLocked starts h's change stream, when it has one, on a context of its own under the current
// watchers' (hostStop ends it alone). Nothing while not serving. n.eng.mu is held.
func (n *Node) startHostWatchLocked(h host.Host) {
	w, ok := h.(host.Watcher)
	if !ok || n.eng.watch == nil {
		return
	}
	ctx, cancel := context.WithCancel(n.eng.watch)
	n.eng.hostStop[h.Kind()] = cancel
	if watch := engineDrivers[h.Kind()].watch; watch != nil {
		watch(n, ctx)
	} else {
		go n.watchHost(ctx, w, n.hostSig[h.Kind()]) // resetSignals built one for every Watcher host
	}
}

func (drivers engineRegistry) reconcile(choice proto.EngineChoice, all []host.Host, on bool, logf engineLog) (hosts, added []host.Host, removed []string) {
	have := map[string]host.Host{}
	for _, h := range all {
		have[h.Kind()] = h
	}
	// The set's hosts in its order (as engineHostsFor builds them), then the others (tmux, botmux) as they were.
	for _, kind := range choice.Hosts {
		h := have[kind]
		switch {
		case !drivers.optional(kind):
		case !on && h != nil:
			removed, h = append(removed, kind), nil
		case on && h == nil:
			if h = drivers.host(kind, logf); h != nil {
				added = append(added, h)
			}
		}
		if h != nil {
			hosts = append(hosts, h)
		}
	}
	for _, h := range all {
		if !slices.Contains(choice.Hosts, h.Kind()) {
			hosts = append(hosts, h)
		}
	}
	return hosts, added, removed
}

// syncExtraEngineHostsLocked applies the module switch to the stored engine choice. It retains other host instances
// and their watchers. The caller holds n.eng.use and ends detached terminal streams after releasing it.
func (n *Node) syncExtraEngineHostsLocked(on bool) (changed bool, terms map[string]*termStream) {
	n.eng.mu.Lock()
	defer n.eng.mu.Unlock()
	choice := n.engineChoiceLocked()
	if !slices.ContainsFunc(choice.Hosts, engineDrivers.optional) || n.hosts == nil {
		return false, nil
	}
	hosts, added, removed := engineDrivers.reconcile(choice, n.hosts.All(), on, n.logf)
	if len(removed) == 0 && len(added) == 0 {
		return false, nil
	}
	n.hosts.Set(hosts...)
	if len(removed) > 0 {
		terms = n.detachHostViews(removed)
	}
	sigs := maps.Clone(n.hostSig)
	if sigs == nil {
		sigs = make(map[string]*watcherSignals)
	}
	for _, kind := range removed {
		if stop := n.eng.hostStop[kind]; stop != nil {
			stop()
			delete(n.eng.hostStop, kind)
		}
		delete(sigs, kind)
	}
	for _, h := range added {
		if _, ok := h.(host.Watcher); ok {
			sigs[h.Kind()] = newWatcherSignals()
		}
	}
	n.hostSig = sigs
	for _, h := range added {
		n.startHostWatchLocked(h)
	}
	n.outsideListGen.Add(1)
	return true, terms
}

// detachHostViews forgets the removed hosts' agents, layouts and terminal streams. A refresh still asking those
// hosts drops its answer (n.engEpoch).
func (n *Node) detachHostViews(kinds []string) map[string]*termStream {
	gone := func(pane string) bool { return slices.Contains(kinds, host.ParsePane(pane).Kind) }
	n.mu.Lock()
	defer n.mu.Unlock()
	n.engEpoch++
	n.sessionProbeList, n.sessionProbeAt = nil, time.Time{}
	terms := map[string]*termStream{}
	for id, s := range n.terms {
		pane, isPane := strings.CutPrefix(id, panePrefix)
		if a, ok := n.agents[id]; !isPane && ok {
			pane = a.PaneID
		}
		if pane != "" && gone(pane) {
			terms[id] = s
			delete(n.terms, id)
		}
	}
	for _, kind := range kinds {
		delete(n.hostAgents, kind)
		delete(n.hostAgyRaw, kind)
		delete(n.layouts, kind)
		delete(n.hostLayoutSeq, kind)
		delete(n.hostAgentsSeq, kind)
	}
	for pane := range n.agyCleared {
		if gone(pane) {
			delete(n.agyCleared, pane)
		}
	}
	for id, a := range n.agents {
		if gone(a.PaneID) {
			delete(n.agents, id)
			delete(n.onAgentsList, id)
		}
	}
	return terms
}

// useEngine switches the node to engine: the old host's agents, places and caches go, its change stream stops, the
// new engine's starts, and a fresh session list goes to the hub once built (in the background: the reply does not wait
// for it). The engine in use already: nothing happens.
//
// Switches take turns (n.eng.use). A refresh running meanwhile drops its result (n.engEpoch), and every terminal
// stream of the old engine ends with terminal.end, so the phone does not hold one of its panes.
func (n *Node) useEngine(ctx context.Context, engine string) error {
	if _, ok := proto.EngineNames[engine]; !ok {
		return fmt.Errorf("unknown engine %q", engine)
	}
	return n.useEngineChoice(ctx, proto.EngineHostsOf(engine))
}

// useEngineChoice switches the node to a set of hosts (useEngine). Only the default changed: nothing is reset, the
// pane-less operations just go elsewhere from now on. The hosts changed: as a switch of engine.
func (n *Node) useEngineChoice(ctx context.Context, c proto.EngineChoice) error {
	c, err := proto.NormalizeEngineChoice(c.Hosts, c.Default)
	if err != nil {
		return err
	}
	n.eng.use.Lock()
	// Checked under n.eng.use: node.configure switches the module under the same lock (applyHubModules), so the switch
	// cannot flip between this check and the set applied below. The handshake sends the saved choice ahead of
	// hub_features. Keep that choice even if the previous connection's switch is off, so the current handoff can
	// restore its extra hosts while retaining its core hosts.
	if !n.sessionListingPending.Load() {
		if err := engineDrivers.checkAvailable(c.Hosts...); err != nil {
			n.eng.use.Unlock()
			return err
		}
	}
	cur := n.engineChoice()
	if proto.SameEngineChoice(cur, c) {
		n.eng.use.Unlock()
		return nil
	}
	if slices.Equal(cur.Hosts, c.Hosts) {
		n.eng.mu.Lock()
		n.eng.set, n.eng.name = &c, proto.LegacyEngine(c)
		n.eng.mu.Unlock()
		n.eng.use.Unlock()
		n.logf("engine: default host now %q", c.Default)
		return nil
	}
	engine := proto.LegacyEngine(c)
	n.eng.mu.Lock()
	n.hosts.Set(nodeHostsFor(c, n.eng.botmux != nil && *n.eng.botmux, n.logf)...)
	n.syncHerdrHostBlocked()
	n.syncBotmuxOwner()
	n.resetSignals()
	n.eng.name, n.eng.set = engine, &c
	n.mu.Lock()
	n.engEpoch++
	epoch := n.engEpoch
	n.agentsGen++
	n.hostAgents, n.hostAgyRaw, n.hostLayoutSeq, n.hostAgentsSeq, n.layouts, n.agents, n.panePIDs, n.codexPanePIDs, n.lastList = nil, nil, nil, nil, nil, map[string]host.Agent{}, map[string]panePID{}, nil, ""
	n.processSessions, n.lastPanes, n.onAgentsList, n.agyBound, n.agyReports, n.agyCleared = nil, nil, nil, nil, nil, nil
	n.sessionProbeList, n.sessionProbeAt = nil, time.Time{}
	terms := n.terms
	n.terms = nil
	n.mu.Unlock()
	n.sent.Forget() // the new engine's list goes once even when the old one's was the same (sessions_sent.go)
	traexCache.Lock()
	traexCache.panes, traexCache.status = map[int]string{}, map[string]traexState{}
	traexCache.Unlock()
	n.startWatchLocked()
	n.eng.mu.Unlock()
	n.eng.use.Unlock()
	n.finishTermStreams(terms, "the machine's terminal engine changed")
	n.logf("engine: now %v (default %q)", c.Hosts, c.Default)

	// The new engine's list goes to the hub when it is ready, not before the reply: building it asks the engine, scans
	// processes and reads every agent's transcript, which on a machine with dozens of agents and cold caches took
	// longer than the hub's 30 s for engine.use, and the app's engine picker waits on that call (#635). Built outside
	// n.eng.use, so a list finished after a later switch is dropped: it would cover the newer engine's until the next
	// poll (the hub would see sessions vanish and finish).
	// On the connection's ctx, not engine.use's: that one ends with the reply (#2645), which is before the list is built.
	n.engLists.Add(1)
	go func() {
		defer n.engLists.Done()
		list, incomplete := n.sessionListWithCompleteness(rpc.ConnContext(ctx), true)
		n.mu.Lock()
		current := n.engEpoch == epoch
		n.mu.Unlock()
		if current {
			n.publish(list, incomplete)
		}
	}()
	return nil
}

// finishTermStreams stops detached streams and tells the hub why. It runs outside the engine and node locks.
func (n *Node) finishTermStreams(terms map[string]*termStream, why string) {
	for id, s := range terms {
		control := s.Driver() != nil || s.IsFit() // a fit gives its size back as its drive ends (terminal_fit.go)
		n.stopTermStream(s)
		if n.peer != nil {
			_ = n.peer.Notify("terminal.end", map[string]any{"session_id": id, "error": why, "control": control})
		}
	}
}

var engineDrivers = engineRegistry{
	proto.EngineHerdr: {newHost: openHerdrHost, watch: func(node *Node, ctx context.Context) {
		go node.watchHerdr(ctx)
		go node.watchFocus(ctx)
	}},
	proto.EngineHerdrCore: {newHost: func(logf engineLog) host.Host {
		client := herdrcore.New()
		client.Log = logf
		return newHerdrCoreHost(client)
	}},
	proto.EngineOrca: {
		newHost: newOrcaEngineHost,
		probe:   probeOrcaEngine,
	},
	proto.EnginePaseo:  {probe: (*Node).paseoEngine},
	proto.EngineCindy:  {probe: (*Node).cindyEngine},
	proto.EngineT3Code: {probe: (*Node).t3codeEngine},
}

func openHerdrHost(logf engineLog) host.Host {
	client := herdr.New()
	client.Log = logf
	if own := herdr.OwnSession(); logf != nil && own != "" {
		if client.Session == own {
			logf("herdr: session %s (%s): this node's data directory has a herdr server of its own", own, client.Socket)
		} else {
			logf("herdr: this node's data directory has its own herdr session (%s), but its environment points at %s: using that, so its Agents belong to whichever node started that server", own, client.Socket)
		}
	}
	return newHerdrHost(client, logf)
}

// herdrCLIVersion is `herdr --version` ("" without herdr): the version without talking to a running herdr.
func herdrCLIVersion(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "herdr", "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "herdr"))
}

func (n *Node) logf(format string, args ...any) {
	if n.logger != nil {
		n.logger.Printf(format, args...)
	}
}

// engines is what node.info reports of each engine on this machine. herdr is available when it answers, its socket
// file is there or its binary is on PATH — when herdr is not a registered host it is not asked: its version comes from
// `herdr --version`. herdr-core when its socket answers hello (the one herdr-core call a node without it makes, once
// per connection). The combined engine when both are there. Orca when its runtime metadata is there and its socket
// answers status.get with a protocol Persona speaks (Note says why not when it answers with another). herdrVersion is
// what the registered herdr host already said ("" when not registered).
func (n *Node) engines(ctx context.Context, herdrVersion string) []proto.Engine {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	hv := herdrVersion
	if hv == "" && n.hosts.Get(host.Herdr) == nil {
		hv = herdrCLIVersion(ctx)
	}
	_, pathErr := exec.LookPath("herdr")
	hcv := herdrcore.New().Version(ctx)
	herdrAvailable := hv != "" || herdr.SocketUp() || pathErr == nil
	coreAvailable := hcv != ""
	rows := []proto.Engine{
		{ID: proto.EngineHerdr, Name: proto.EngineNames[proto.EngineHerdr], Available: herdrAvailable, Version: hv},
		{ID: proto.EngineHerdrCore, Name: proto.EngineNames[proto.EngineHerdrCore], Available: coreAvailable, Version: hcv},
		// The combined choice is selectable only when both runtimes are there; its version is left out (the picker
		// already shows each runtime's version on its own row).
		{ID: proto.EngineHerdrBoth, Name: proto.EngineNames[proto.EngineHerdrBoth], Available: herdrAvailable && coreAvailable},
	}
	for _, kind := range proto.EngineHostIDs {
		if driver, builtin := engineDrivers[kind]; !builtin {
			rows = append(rows, probeExtraEngine(ctx, kind))
		} else if driver.probe != nil {
			rows = append(rows, driver.probe(n, ctx))
		}
	}
	return rows
}

var extraEngines = func() (engineport.Drivers, bool) {
	return engineport.Get(nodeModules())
}

// probeExtraEngines controls whether node.info probes external Tern/Rex binaries; TestMain disables it so unrelated
// tests never invoke binaries installed on a developer's machine.
var probeExtraEngines = true

func probeExtraEngine(ctx context.Context, kind string) proto.Engine {
	var extra engineport.Drivers
	if probeExtraEngines {
		extra, _ = extraEngines()
	}
	return extra.Probe(ctx, kind)
}

func ternEngine(ctx context.Context) proto.Engine { return probeExtraEngine(ctx, proto.EngineTern) }
func rexEngine(ctx context.Context) proto.Engine  { return probeExtraEngine(ctx, proto.EngineRex) }
