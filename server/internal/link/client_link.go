package link

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/linkwire"
)

type livePins struct {
	mu     sync.RWMutex
	fp     string
	fpNext string
}

func (p *livePins) get() (string, string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.fp, p.fpNext
}

func (p *livePins) set(fp, fpNext string) {
	p.mu.Lock()
	p.fp, p.fpNext = fp, fpNext
	p.mu.Unlock()
}

// link is one live link to the hub.
type link struct {
	conn      *websocket.Conn
	ep        Endpoint
	baseURL   string       // https base URL for streams (ep.URL when direct; tunnelBaseURL when over SSH)
	tunnel    *sshTunnel   // non-nil when this link runs over an SSH tunnel
	proxy     string       // the outbound proxy it runs through, without credentials (Status.Proxy); "" when none
	entry     string       // the entry hub it runs through (KindEntry, Status.Address); "" when none
	local     netip.Addr   // this side's address of the link's TCP connection
	streams   *http.Client // checked the same way (pin or system CAs); streams go where the link went
	pins      livePins     // live active/staged hub SPKI pins updated atomically across smooth TLS rotation
	entryPins livePins     // live active/staged entry-hub SPKI pins for outer CONNECT tunnels
	token     string
	// Initial dials learn only from authenticated upgrades on the same detected network.
	directNetwork string
	directSamples map[Endpoint]time.Duration
	firstFrame    <-chan controlFrame        // readiness owns the first read until serve takes it
	eps           atomic.Pointer[[]Endpoint] // immutable once published by the control reader
	named         atomic.Bool                // the hub has advertised support for renames
	// gen counts this run's links, this one included (Status.Conn): the app's confirmations say which link's they are.
	gen uint64
	// again: link.json turned out to hold another pairing while writing to it (errPairedAgain); serve ends the link.
	again chan struct{}
}

// directHandoff carries the accepted direct socket and the configuration used to validate it.
type directHandoff struct {
	candidate *link
	config    *Config
}

type controlFrame struct {
	data []byte
	err  error
}

func (l *link) closeNow() {
	l.conn.CloseNow()
	l.tunnel.close()
}

func (l *link) tunnelDone() <-chan struct{} {
	if l.tunnel == nil {
		return nil
	}
	return l.tunnel.done
}

func (l *link) setEndpoints(eps []Endpoint) { l.eps.Store(new(slices.Clone(eps))) }

// dialVia races the candidates and keeps streams on the winning route.
func dialVia(ctx context.Context, c *Config, eps []Endpoint, p *url.URL) (*link, error) {
	return dialViaNetwork(ctx, c, eps, p, nil)
}

func dialViaNetwork(ctx context.Context, c *Config, eps []Endpoint, p *url.URL, memory *routeMemory) (*link, error) {
	candidates := Ranked(eps)
	var groups []int
	var network string
	var samples map[Endpoint]time.Duration
	var observe func(Endpoint, time.Duration)
	if p == nil {
		groups = directGroups(candidates)
		if groups != nil && memory != nil {
			network = memory.directNetwork()
		}
		if network != "" {
			memory.direct.networks[network].order(candidates, groups)
			samples = make(map[Endpoint]time.Duration)
			observe = func(ep Endpoint, rtt time.Duration) { samples[ep] = rtt }
		}
	}
	l, ep, err := raceCandidates(ctx, candidates, true, groups, observe, func(ctx context.Context, ep Endpoint, ordinal int) (*link, error) {
		var local net.Addr
		hc := hubClient(c, p, func(raw net.Conn) { local = raw.LocalAddr() })
		defer hc.CloseIdleConnections()
		conn, err := controlSocket(ctx, hc, ep.URL, c.Token, ep.Kind, ordinal)
		if err != nil {
			return nil, err
		}
		candidate := &link{conn: conn, local: addrOf(local), token: c.Token}
		if groups != nil && groups[ordinal-1] != 0 {
			if err := candidate.verifyReady(ctx, dialTimeout); err != nil {
				return nil, err
			}
		}
		return candidate, nil
	}, (*link).closeNow)
	if err != nil {
		return nil, err
	}
	l.pins.set(c.FP, c.FPNext)
	l.streams = hubClientLive(c, p, nil, &l.pins)
	l.ep = ep
	l.baseURL = ep.URL
	if len(samples) > 0 {
		l.directNetwork, l.directSamples = network, samples
	}
	if p != nil {
		l.proxy = RedactedProxy(p.String())
	}
	return l, nil
}

// addrOf is the IP of a connection's local address; the zero Addr when there is none.
func addrOf(addr net.Addr) netip.Addr {
	if a, ok := addr.(*net.TCPAddr); ok {
		return a.AddrPort().Addr().Unmap()
	}
	if addr != nil {
		if a, err := netip.ParseAddrPort(addr.String()); err == nil {
			return a.Addr().Unmap()
		}
	}
	return netip.Addr{}
}

func controlSocket(ctx context.Context, client *http.Client, base, token, kind string, ordinal int) (*websocket.Conn, error) {
	options := &websocket.DialOptions{HTTPClient: client, HTTPHeader: bearer(token)}
	ws, resp, err := diagnosticDial(ctx, wsURL(base, Path), options, "control", kind, ordinal)
	if err != nil {
		return nil, handshakeError(resp, err)
	}
	ws.SetReadLimit(1 << 20)
	return ws, nil
}

// The hub can return HTTP 101 before the manager relay is ready. A pong proves the
// relay can read our frames without sending a hello that would replace the active link.
// This closes an unusable socket and preserves the peer's close reason for retry policy.
func (l *link) verifyReady(ctx context.Context, timeout time.Duration) error {
	first := make(chan controlFrame, 1)
	l.firstFrame = first
	pingCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		// The socket owns this read across dial context cancellation and handover.
		_, data, err := l.conn.Read(context.Background())
		first <- controlFrame{data, err}
		if err != nil {
			cancel()
		}
	}()
	if err := l.ping(pingCtx, timeout); err != nil {
		l.closeNow()
		l.firstFrame = nil
		if frame := <-first; websocket.CloseStatus(frame.err) != -1 ||
			(frame.err != nil && ctx.Err() == nil && errors.Is(err, context.Canceled)) {
			return frame.err
		}
		return err
	}
	return nil
}

func (l *link) readControl(ctx context.Context) ([]byte, error) {
	if first := l.firstFrame; first != nil {
		l.firstFrame = nil
		select {
		case frame := <-first:
			return frame.data, frame.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	_, data, err := l.conn.Read(ctx)
	return data, err
}

func validStreamID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// serve owns each candidate until it returns an accepted handoff to its caller.
func (l *link) serve(ctx context.Context, c *Config, o Options, rep *reporter, memory *routeMemory) (*directHandoff, error) {
	if c.FP != "" {
		l.pins.set(c.FP, c.FPNext)
	}
	l.again = make(chan struct{}, 1)
	l.setEndpoints(c.Endpoints)
	ctx, cancel := context.WithCancelCause(ctx)
	directReady := o.directReady
	if cap(directReady) < 1 {
		directReady = make(chan *directHandoff, 1)
	}
	var monitor sync.WaitGroup
	defer func() {
		// Join the publisher and reclaim a winner that raced the old connection's read failure.
		cancel(nil)
		monitor.Wait()
		select {
		case handoff := <-directReady:
			handoff.candidate.closeNow()
		default:
		}
	}()
	defer l.closeNow()
	defer l.streams.CloseIdleConnections()
	helloAddr := l.ep.URL
	if l.ep.Kind == KindSSH {
		helloAddr = ""
	}
	hello := Message{Type: "hello", Machine: c.Machine, Version: o.Version, Address: helloAddr, Features: []string{FeatureAttention}}
	if err := l.send(ctx, hello); err != nil {
		return nil, err
	}
	since := time.Now()
	status := c.activeStatus("connected")
	status.Conn, status.Since, status.Node = l.gen, &since, "unknown"
	status.Address, status.Kind, status.Proxy = cmp.Or(l.entry, l.ep.URL), l.ep.Kind, l.proxy
	rep.replace(status)
	if memory != nil {
		memory.connected(l.ep.Kind)
		if l.directNetwork != "" && automaticDirect(l.ep) && memory.directNetwork() == l.directNetwork {
			history := memory.direct.history(l.directNetwork)
			for ep, elapsed := range l.directSamples {
				history.observe(ep, elapsed, 0)
			}
			history.preferred = l.ep
		}
	}
	go l.renames(ctx, o, rep)
	go l.presence(ctx, o)
	go l.confirms(ctx, o)
	o.Logf("link: connected to %s (%s)", l.ep.URL, l.ep.Kind) // a proxy is only "proxy" here: the log never names it
	beat := make(chan heartbeat, 1)
	monitor.Go(func() { l.monitor(ctx, cancel, c, o, memory, directReady, beat) })
	for {
		data, err := l.readControl(ctx)
		if err != nil {
			if ctx.Err() == nil {
				select {
				case handoff := <-directReady:
					return handoff, errDirectReady
				default:
				}
			}
			if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
				return nil, cause
			}
			return nil, err
		}
		var m Message
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "endpoints":
			l.endpoints(m, c, o, rep)
			select { // only the latest counts
			case <-beat:
			default:
			}
			beat <- o.heartbeatOf(m)
		case "renamed":
			l.renamed(m, c, o, rep)
		case "attention":
			if m.Attention != nil { // the status is reset on every connect: a summary never outlives its link
				rep.set(func(s *Status) { s.Attention = m.Attention })
			}
		case "node":
			rep.set(func(s *Status) {
				s.Node, s.NodeError = "offline", m.Error
				if m.Online {
					s.Node, s.NodeError = "online", ""
				}
			})
		case "open":
			if !validStreamID(m.ID) {
				continue
			}
			go func(id string) {
				if err := l.forward(ctx, id, o.Target); err != nil && ctx.Err() == nil {
					o.Logf("link: stream %s: %s", id, ErrorText(i18n.En, err))
					_ = l.send(ctx, Message{Type: "open_failed", ID: id, Error: err.Error()})
					rep.streamFailure(ctx, l.gen, err.Error())
				}
			}(m.ID)
		}
	}
}

// monitor owns outstanding pings and any candidate waiting to replace the control connection.
func (l *link) monitor(ctx context.Context, cancel context.CancelCauseFunc, c *Config, o Options, memory *routeMemory, directReady chan<- *directHandoff, beat <-chan heartbeat) {
	drop := func(err error) {
		cancel(err)
		l.conn.CloseNow()
	}
	// reconnect ends the link the way the hub expects for one that comes straight back (runActive dials at once).
	reconnect := func(err error) {
		cancel(err)
		_ = l.conn.Close(websocket.StatusNormalClosure, "reconnect")
	}
	hb := heartbeat{every: o.PingEvery, timeout: o.PingTimeout}
	t := time.NewTicker(hb.every)
	defer t.Stop()
	// Check at the first tick too, since a pairing may have changed during the dial.
	pairT := time.NewTicker(cmp.Or(o.PairCheck, pairCheck))
	defer pairT.Stop()
	// Fallback recovery is independent of the slower automatic direct measurements.
	fallback := (l.ep.Kind == KindProxy && !c.ProxyAlways) || (l.ep.Kind == KindSSH && c.SSH != nil && !c.SSH.Always) ||
		l.ep.Kind == KindEntry
	if c.ProxyFirst {
		fallback = l.ep.Kind != KindProxy && !c.ProxyAlways && (c.SSH == nil || !c.SSH.Always)
	}
	followProxy := fallback || l.ep.Kind == KindProxy
	var directC <-chan time.Time
	if fallback {
		directT := time.NewTicker(cmp.Or(o.DirectRetryEvery, DirectRetryEvery))
		defer directT.Stop()
		directC = directT.C
	}
	var seen fileStamp
	var looked bool
	// An outstanding ping must allow immediate redial and network-change checks.
	type pong struct {
		check bool
		err   error
	}
	pongs := make(chan pong)
	var directProbe <-chan *link // non-nil until its one dial result is claimed
	var rttTicker *time.Ticker
	var rttTick <-chan time.Time
	var rttRound <-chan []time.Duration
	var roundScope, dialScope, streakScope directCheckScope
	var streak directRecheck
	var unknown *directHistory
	var network string
	var generation uint64
	interval := cmp.Or(o.directRecheckEvery, directRecheckEvery)
	peers := func() []Endpoint {
		if memory == nil || c.ProxyAlways || c.ProxyFirst || (c.SSH != nil && c.SSH.Always) {
			return nil
		}
		return directPeers(*l.eps.Load(), l.ep)
	}
	refreshTicker := func() {
		if len(peers()) > 1 {
			if rttTicker == nil {
				rttTicker = time.NewTicker(interval)
				rttTick = rttTicker.C
				network = memory.directNetwork()
			}
		} else if rttTicker != nil {
			rttTicker.Stop()
			rttTicker, rttTick = nil, nil
			generation++
			streak = directRecheck{}
		}
	}
	refreshTicker()
	currentScope := func() directCheckScope {
		return directCheckScope{network: memory.directNetwork(), generation: generation, peers: peers()}
	}
	currentCfg := func() Config {
		snap := Config{
			Hub:         c.Hub,
			Machine:     c.Machine,
			Trust:       c.Trust,
			Token:       c.Token,
			SSH:         c.SSH,
			Proxy:       c.Proxy,
			ProxyFirst:  c.ProxyFirst,
			ProxyAlways: c.ProxyAlways,
		}
		if c.FP != "" {
			snap.FP, snap.FPNext = l.pins.get()
		}
		return snap
	}
	probeCfg := func() Config {
		snap := currentCfg()
		return Config{Hub: snap.Hub, FP: snap.FP, FPNext: snap.FPNext, Trust: snap.Trust, Token: snap.Token}
	}
	var beating, checking bool
	defer func() {
		if rttTicker != nil {
			rttTicker.Stop()
		}
		if rttRound != nil {
			<-rttRound
		}
		// Drain the outstanding dial before releasing this link's ownership.
		if directProbe != nil {
			if candidate := <-directProbe; candidate != nil {
				candidate.closeNow()
			}
		}
	}()
	ping := func(check bool, d time.Duration) {
		go func() {
			err := l.ping(ctx, d)
			select {
			case pongs <- pong{check, err}:
			case <-ctx.Done():
			}
		}()
	}
	startCandidate := func(eps []Endpoint, proxy *url.URL) {
		result := make(chan *link, 1)
		directProbe = result
		timeout := hb.check()
		pc := probeCfg()
		go func() {
			candidate, _ := dialViaNetwork(ctx, &pc, eps, proxy, memory)
			if !fallback && candidate != nil {
				if err := candidate.verifyReady(ctx, timeout); err != nil {
					candidate = nil
				}
			}
			result <- candidate
		}()
	}
	tryPrimary := func() {
		if !fallback || directProbe != nil {
			return
		}
		eps := *l.eps.Load() // initialized before starting the probe loop
		if len(eps) == 0 {
			return
		}
		var proxy *url.URL
		if c.ProxyFirst {
			var err error
			proxy, eps, err = proxyRoute(&Config{Endpoints: eps, Proxy: c.Proxy})
			if proxy == nil || err != nil {
				return
			}
		}
		startCandidate(eps, proxy)
	}
	startRecheck := func() {
		if rttRound != nil || directProbe != nil {
			return
		}
		scope := currentScope()
		if len(scope.peers) < 2 {
			return
		}
		snap := currentCfg()
		if next := directHandoffConfig(o.Path, &snap, l.ep); next == nil || !slices.Equal(scope.peers, directPeers(next.Endpoints, l.ep)) {
			return
		}
		network, roundScope = scope.network, scope
		result := make(chan []time.Duration, 1)
		rttRound = result
		pc := probeCfg()
		go func() { result <- measureDirect(ctx, &pc, scope.peers, l.ep) }()
	}
	var recheckPending bool
	for {
		if recheckPending && rttRound == nil && directProbe == nil {
			recheckPending = false
			if rttTicker != nil {
				startRecheck()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-l.tunnelDone():
			if ctx.Err() == nil {
				drop(l.tunnel.classifyExit(l.tunnel.waitErr))
			}
			return
		case candidate := <-directProbe:
			directProbe = nil
			if candidate == nil {
				continue
			}
			if ctx.Err() != nil {
				candidate.closeNow()
				return
			}
			snap := currentCfg()
			next := directHandoffConfig(o.Path, &snap, candidate.ep)
			if !fallback {
				if next == nil || !dialScope.equal(currentScope()) || !slices.Equal(dialScope.peers, directPeers(next.Endpoints, l.ep)) {
					candidate.closeNow()
					continue
				}
				candidate.directNetwork = dialScope.network
				o.Logf("link: switching to a verified direct hub route")
			} else if next == nil {
				candidate.closeNow()
				reconnect(errRepaired)
				return
			} else if c.ProxyFirst {
				o.Logf("link: proxy reachable again; switching back to proxy")
			} else {
				o.Logf("link: direct hub reachable again; switching off %s", l.ep.Kind)
			}
			if ctx.Err() != nil {
				candidate.closeNow()
				return
			}
			directReady <- &directHandoff{candidate: candidate, config: next}
			_ = l.conn.Close(websocket.StatusNormalClosure, "reconnect")
			return
		case <-directC:
			tryPrimary()
		case <-rttTick:
			startRecheck()
		case samples := <-rttRound:
			rttRound = nil
			if ctx.Err() != nil || !roundScope.equal(currentScope()) {
				streak = directRecheck{}
				continue
			}
			if !roundScope.equal(streakScope) {
				streak, streakScope = directRecheck{}, roundScope
				unknown = nil
			}
			history := memory.direct.history(roundScope.network)
			if history == nil {
				if unknown == nil {
					unknown = &directHistory{routes: make(map[Endpoint]directSample)}
				}
				history = unknown
			}
			if challenger := streak.confirm(history, l.ep, roundScope.peers, samples); challenger.URL != "" {
				snap := currentCfg()
				next := directHandoffConfig(o.Path, &snap, challenger)
				if next != nil && slices.Equal(roundScope.peers, directPeers(next.Endpoints, l.ep)) {
					dialScope = roundScope
					startCandidate([]Endpoint{challenger}, nil)
				}
			}
		case p := <-pongs:
			why := "link-errors.heartbeat_timeout"
			if p.check {
				checking, why = false, "link-errors.heartbeat_after_network_change"
			} else {
				beating = false
			}
			if p.err != nil && ctx.Err() == nil {
				drop(NewTextError(why, p.err))
				return
			}
		case b := <-beat:
			refreshTicker()
			if b == hb {
				continue
			}
			if b.every != hb.every {
				t.Reset(b.every)
			}
			hb = b
			o.Logf("link: heartbeat every %s, %s for a pong", hb.every, hb.timeout)
		case <-t.C:
			if !beating {
				beating = true
				ping(false, hb.timeout)
			}
		case <-o.Check:
			if l.localGone(memory) {
				drop(NewTextError("link-errors.network_address_gone", nil))
				return
			}
			if !checking {
				checking = true
				ping(true, hb.check())
			}
			tryPrimary()
			if rttTicker != nil {
				if now := memory.directNetwork(); now == "" || now != network {
					network = now
					generation++
					streak = directRecheck{}
					rttTicker.Reset(interval)
					recheckPending = true
				}
			}
		case <-o.Redial:
			reconnect(errRedial)
			return
		case <-pairT.C:
			// Ignore the link's own writes when the active pairing is unchanged.
			if now := stampOf(o.Path); !looked || !now.Equal(seen) {
				looked, seen = true, now
				snap := currentCfg()
				if repaired(o.Path, &snap, followProxy) {
					reconnect(errRepaired)
					return
				}
			}
		case <-l.again:
			reconnect(errRepaired)
			return
		}
	}
}

// Check the direct endpoint and its pairing and policy against disk before handover.
func directHandoffConfig(path string, current *Config, ep Endpoint) *Config {
	next, err := Load(path)
	if err != nil || next.CurrentMode() != ModeActive || !next.sameActivePairing(current) || next.ProxyAlways || current.ProxyAlways ||
		next.ProxyFirst != current.ProxyFirst || next.Proxy != current.Proxy || (next.SSH != nil && next.SSH.Always) {
		return nil
	}
	candidates := next.Endpoints
	if next.ProxyFirst {
		proxy, eps, err := proxyRoute(next)
		if err != nil || proxy == nil {
			return nil
		}
		candidates = eps
	}
	if !slices.Contains(candidates, ep) {
		return nil
	}
	return next
}

func manualEndpoints(eps []Endpoint) []Endpoint {
	var manual []Endpoint
	for _, e := range eps {
		if e.Manual {
			manual = append(manual, e)
		}
	}
	return manual
}

// endpoints merges advertised candidates with manual addresses and updates the hub's display names.
func (l *link) endpoints(m Message, c *Config, o Options, rep *reporter) {
	name, machine := clipName(m.HubName), clipName(m.MachineName)
	if machine != "" {
		l.named.Store(true)
	}
	var via []Entry
	if m.Via != nil {
		via = cleanEntries(*m.Via)
		// The entry hub this link runs through stays, last, until the link runs another way: a list sent before the
		// hub saw the entry hub again must not strand a computer that reaches the hub only through it.
		if i := slices.IndexFunc(c.Via, func(e Entry) bool { return e.URL == l.entry }); i >= 0 &&
			!slices.ContainsFunc(via, func(e Entry) bool { return e.URL == l.entry }) {
			via = append(via[:min(len(via), linkwire.MaxEntries-1)], c.Via[i])
		}
	}
	curFP, curFPNext := l.pins.get()
	_, _, pinChanged := ApplyPinAnnouncement(curFP, curFPNext, m.FP, m.FPNext)
	newVia := m.Via != nil && !slices.Equal(via, c.Via)
	if len(m.Endpoints) > 0 || newVia || pinChanged || (name != "" && name != c.HubName) || (machine != "" && machine != c.MachineName) {
		var eps []Endpoint
		var saved []Entry
		var savedFP, savedFPNext string
		ok := l.updatePairing(o.Path, c.Token, func(f *Config) {
			f.HubName, f.MachineName = cmp.Or(name, f.HubName), cmp.Or(machine, f.MachineName)
			if len(m.Endpoints) > 0 {
				hub := manualEndpoints(f.Endpoints)
				for _, e := range m.Endpoints {
					if strings.HasPrefix(e.URL, "https://") {
						hub = append(hub, Endpoint{URL: e.URL, Kind: e.Kind})
					}
				}
				f.Endpoints = hub
			}
			if m.Via != nil {
				// The hub's entry hubs now, with the one this link runs through kept last (above): the next dial uses
				// them. That one leaves with the first list after the link runs another way.
				f.Via = via
			}
			if f.FP != "" && m.FP != "" {
				if nextFP, nextFPNext, changed := ApplyPinAnnouncement(f.FP, f.FPNext, m.FP, m.FPNext); changed {
					f.FP, f.FPNext = nextFP, nextFPNext
				}
			}
			eps, saved, savedFP, savedFPNext = f.Endpoints, f.Via, f.FP, f.FPNext
		})
		if !ok {
			return
		}
		if pinChanged && savedFP != "" {
			l.pins.set(savedFP, savedFPNext)
			if savedFP != curFP && l.streams != nil {
				l.streams.CloseIdleConnections()
			}
		}
		if l.entry != "" && m.Via != nil {
			if i := slices.IndexFunc(saved, func(e Entry) bool { return e.URL == l.entry }); i >= 0 && saved[i].FP != "" {
				oldEntryFP, _ := l.entryPins.get()
				if oldEntryFP != "" {
					l.entryPins.set(saved[i].FP, saved[i].FPNext)
					if saved[i].FP != oldEntryFP && l.streams != nil {
						l.streams.CloseIdleConnections()
					}
				}
			}
		}
		c.Endpoints, c.Via = eps, saved
		l.setEndpoints(eps)
		c.HubName, c.MachineName = cmp.Or(name, c.HubName), cmp.Or(machine, c.MachineName)
		if newVia {
			o.Logf("link: the hub names %d entry hubs", len(saved))
		}
	}
	rep.set(func(s *Status) {
		s.Endpoints = Ranked(c.Endpoints)
		s.HubName = c.HubName
		s.MachineName = c.MachineName
		if m.MeshHubs > 0 {
			s.MeshHubs = min(m.MeshHubs, 999)
		}
		s.Pending = m.Pending
	})
}

func (l *link) updatePairing(path, token string, change func(*Config)) bool {
	err := Update(path, func(c *Config) error {
		if c.Token != token {
			return errPairedAgain
		}
		change(c)
		return nil
	})
	if errors.Is(err, errPairedAgain) {
		trySend(l.again, struct{}{})
	}
	return err == nil
}

func (c *Config) sameActivePairing(other *Config) bool {
	return c.Hub == other.Hub && c.Machine == other.Machine && PinsIntersect(c.FP, c.FPNext, other.FP, other.FPNext) &&
		c.Trust == other.Trust && c.Token == other.Token && c.SSH.Equal(other.SSH)
}

// A changed pairing, tunnel or effective proxy policy ends the old link. Transient read errors keep it up.
func repaired(path string, c *Config, followProxy bool) bool {
	f, err := Read(path)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return !f.sameActivePairing(c) ||
		f.ProxyFirst != c.ProxyFirst || f.ProxyAlways != c.ProxyAlways || (followProxy && f.Proxy != c.Proxy)
}

// heartbeat is how a link is pinged: every, and how long a pong may take; hub: the hub said so (endpoints).
type heartbeat struct {
	every, timeout time.Duration
	hub            bool
}

// heartbeatOf clamps the negotiated interval and uses local defaults for old hubs.
func (o Options) heartbeatOf(m Message) heartbeat {
	if every, timeout, ok := PingTimesMS(int64(m.PingMS), int64(m.PingTimeoutMS)); ok {
		return heartbeat{every, timeout, true}
	}
	return heartbeat{o.PingEvery, o.PingTimeout, false}
}

// check allows the negotiated pong timeout on a slow link after a network change.
func (h heartbeat) check() time.Duration {
	if h.hub {
		return max(checkPing, h.timeout)
	}
	return checkPing
}

// clipName keeps a hub's name to one short line of printable text: it is shown in a menu and a terminal.
func clipName(s string) string { return clipText(s, 80) }

// Send the app's current presence on connect and on each app refresh. Only the app extends its TTL.
func (l *link) presence(ctx context.Context, o Options) {
	if o.Presence == nil {
		return
	}
	for {
		if p, ok := o.Presence.Latest(time.Now()); ok {
			m := Message{Type: "presence", Active: p.Active, Notifies: p.Notifies, TTLMS: p.TTLMS}
			if err := l.send(ctx, m); err != nil && ctx.Err() == nil {
				o.Logf("link: presence: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-o.Presence.Poked():
		}
	}
}

// Forward confirmations for this connection generation. The app may still have an earlier one queued.
func (l *link) confirms(ctx context.Context, o Options) {
	if o.Confirms == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-o.Confirms.C():
			if c.Conn != l.gen {
				continue
			}
			if err := l.send(ctx, Message{Type: "rang", InteractionID: c.Card}); err != nil && ctx.Err() == nil {
				o.Logf("link: rang: %v", err)
			}
		}
	}
}

func (l *link) send(ctx context.Context, m Message) error {
	b, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(ctx, PingTimeout)
	defer cancel()
	return l.conn.Write(ctx, websocket.MessageText, b)
}

func (l *link) ping(ctx context.Context, d time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return l.conn.Ping(ctx)
}

// localGone: the address the link's TCP connection left from is no longer on this computer (another network).
func (l *link) localGone(memory *routeMemory) bool {
	if !l.local.IsValid() && (memory == nil || memory.hint.Kind == "") {
		return false
	}
	addresses := net.InterfaceAddrs
	if memory != nil {
		addresses = memory.addresses
	}
	addrs, err := addresses()
	if memory != nil && memory.hint.Kind != "" {
		memory.invalidateNetwork(routeNetwork(addrs, err))
	}
	if !l.local.IsValid() || err != nil {
		return false
	}
	for _, a := range addrs {
		if interfaceIP(a) == l.local.WithZone("") {
			return false
		}
	}
	return true
}

// forward opens only the resident node socket and bridges it to the hub's stream.
func (l *link) forward(ctx context.Context, id, target string) error {
	node, err := dialNode(ctx, target)
	if err != nil {
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		return nodeMissing(runtime.GOOS, target)
	}
	defer node.Close()
	dctx, dcancel := context.WithTimeout(ctx, dialTimeout) // the handshake only: the stream lives as long as the link
	defer dcancel()
	ws, resp, err := diagnosticDial(dctx, wsURL(cmp.Or(l.baseURL, l.ep.URL), StreamPath+"?id="+id), &websocket.DialOptions{
		HTTPClient: l.streams, HTTPHeader: bearer(l.token), CompressionMode: StreamCompression}, "stream", l.ep.Kind, 1)
	if err != nil {
		return NewTextError("link-errors.stream_open_failed", handshakeError(resp, err))
	}
	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer nc.Close()
	bridgeNode(node, nc)
	return nil
}

func dialNode(ctx context.Context, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	return d.DialContext(ctx, "unix", target)
}

var streamBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func copyStream(dst io.Writer, src io.Reader) {
	buf := streamBuffers.Get().(*[32 << 10]byte)
	_, _ = io.CopyBuffer(dst, src, buf[:])
	streamBuffers.Put(buf)
}

// Drain the node's reply after half-closing its write side. Closing both peers releases any blocked inbound copy.
func bridgeNode(node net.Conn, ws io.ReadWriter) {
	go func() {
		copyStream(node, ws)
		if u, ok := node.(*net.UnixConn); ok {
			_ = u.CloseWrite()
		}
	}()
	copyStream(ws, node)
}

// renames forwards fresh requests once the hub has advertised support for names.
func (l *link) renames(ctx context.Context, o Options, rep *reporter) {
	t := time.NewTicker(renamePoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		req, ok := takeRename(o.Path, time.Now())
		if !ok {
			continue
		}
		if !l.named.Load() {
			rep.set(func(s *Status) { s.Rename = &RenameResult{ID: req.ID, Code: RenameUnsupported} })
			continue
		}
		o.Logf("link: asking the hub to rename this computer")
		if err := l.send(ctx, Message{Type: "rename", ID: req.ID, MachineName: req.Name}); err != nil {
			rep.set(func(s *Status) { s.Rename = &RenameResult{ID: req.ID, Code: RenameOffline, Error: err.Error()} })
		}
	}
}

// renamed takes in the hub's answer to a rename: the new name is kept in link.json, as endpoints' is.
func (l *link) renamed(m Message, c *Config, o Options, rep *reporter) {
	res := RenameResult{ID: clipText(m.ID, 64), Code: clipText(m.Code, 64), Error: clipText(m.Error, 300)}
	if res.Code == "" && res.Error == "" {
		res.Name = clipName(m.MachineName)
		l.keepMachineName(res.Name, c, o)
	}
	o.Logf("link: rename: %s", cmp.Or(res.Code, "done"))
	rep.set(func(s *Status) {
		s.MachineName = c.MachineName
		s.Rename = &res
	})
}

// keepMachineName keeps what the hub calls this computer in link.json (and c), when it changed.
func (l *link) keepMachineName(name string, c *Config, o Options) {
	if name == "" || name == c.MachineName {
		return
	}
	if l.updatePairing(o.Path, c.Token, func(f *Config) { f.MachineName = name }) {
		c.MachineName = name
	}
}
