package link

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/linkwire"
)

// Entry hubs (docs/operations/link.md "Entry hubs"): a hub in a private network stays reachable through a mesh member
// the computer can reach. The hub names its online public members (Config.Via) and lists its own tunnel address,
// https://<hub id>.persona.invalid:<TLS port>, among its endpoints. When the hub does not answer directly, Link opens an
// HTTP CONNECT to that address through a member and runs the hub's pinned TLS inside it, as on a direct connection: the
// member only relays encrypted bytes and gains nothing.

// KindEntry identifies a route through an entry hub in status, errors and route memory.
const KindEntry = "entry"

// Entry is one entry hub the hub named.
type Entry = linkwire.Entry

// tunnelSuffix ends the hub's own name on an entry hub's tunnel (internal/hub, linkTunnelHost).
const tunnelSuffix = ".persona.invalid"

// cleanEntries keeps the usable entries in their order: https URLs without credentials, query or fragment (a path is
// dropped: CONNECT names only a host), each once, at most linkwire.MaxEntries.
func cleanEntries(in []Entry) []Entry {
	var out []Entry
	seen := map[string]bool{}
	for _, e := range in {
		u, err := url.Parse(strings.TrimSpace(e.URL))
		if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
			u.Fragment != "" || strings.HasSuffix(u.Host, ":") || (u.Port() != "" && !validPort(u.Port())) ||
			strings.HasSuffix(strings.ToLower(u.Hostname()), tunnelSuffix) {
			continue
		}
		clean := Entry{URL: "https://" + strings.ToLower(u.Host), FP: strings.TrimSpace(e.FP), FPNext: strings.TrimSpace(e.FPNext)}
		if clean.FP == "" || clean.FPNext == clean.FP || !ValidPin(clean.FPNext) {
			clean.FPNext = ""
		}
		if seen[clean.URL] {
			continue
		}
		seen[clean.URL] = true
		if out = append(out, clean); len(out) == linkwire.MaxEntries {
			break
		}
	}
	return out
}

// viaOfPairLink reads a pairing link's entry hubs: via, each with the pins at the same place in via_fp / via_fp_next when present.
func viaOfPairLink(q url.Values) []Entry {
	pins := q["via_fp"]
	nextPins := q["via_fp_next"]
	var entries []Entry
	for i, raw := range q["via"] {
		e := Entry{URL: raw}
		if i < len(pins) {
			e.FP = pins[i]
		}
		if i < len(nextPins) {
			e.FPNext = nextPins[i]
		}
		entries = append(entries, e)
	}
	return cleanEntries(entries)
}

// entryTarget is the hub's tunnel address among c's endpoints, the one an entry hub opens a CONNECT to; "" when the hub
// advertised none. Only a pinned hub has one: its key, not the made-up name, proves the hub at the end of the tunnel.
func entryTarget(c *Config) string {
	if c.FP == "" {
		return ""
	}
	// The hub's own name; any, before the suffix, for a pairing that does not say which hub it is.
	named := func(host string) bool { return host == strings.ToLower(c.Hub)+tunnelSuffix }
	if c.Hub == "" {
		named = func(host string) bool { return len(host) > len(tunnelSuffix) && strings.HasSuffix(host, tunnelSuffix) }
	}
	for _, ep := range c.Endpoints {
		u, err := url.Parse(ep.URL)
		if err != nil || u.Scheme != "https" || !validPort(u.Port()) {
			continue
		}
		if host := strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")); named(host) {
			return "https://" + net.JoinHostPort(host, u.Port())
		}
	}
	return ""
}

// entryRoute is the hub's tunnel address and the entry hubs that lead to it; none unless c has both.
func entryRoute(c *Config) (string, []Entry) {
	entries := cleanEntries(c.Via)
	if len(entries) == 0 {
		return "", nil
	}
	target := entryTarget(c)
	if target == "" {
		return "", nil
	}
	return target, entries
}

// EntryHubs are the entry hubs Link may tunnel through to the hub, in the order it tries them; none when the hub named
// none or did not advertise its own tunnel address.
func (c *Config) EntryHubs() []Entry {
	_, entries := entryRoute(c)
	return entries
}

// entryCandidates are the entries as race candidates: the entry hub's address, which failures name.
func entryCandidates(entries []Entry) []Endpoint {
	out := make([]Endpoint, len(entries))
	for i, e := range entries {
		out[i] = Endpoint{URL: e.URL, Kind: KindEntry}
	}
	return out
}

// entryClient reaches the hub through entry e with the hub's own TLS check; onConn sees each connection to e.
func entryClient(c *Config, e Entry, onConn func(net.Conn)) *http.Client {
	return entryClientLive(c, e, onConn, nil, nil)
}

func entryClientLive(c *Config, e Entry, onConn func(net.Conn), hubPins, entryPins *livePins) *http.Client {
	return tlsClient(hubTLSConfigLive(c, hubPins), entryDialLive(e, onConn, entryPins), nil)
}

// entryDial opens a CONNECT tunnel through entry e to the address the transport dials (the hub's tunnel name). The
// member is checked first and on its own: with its pin(s) when the hub gave them, else with the system's CAs and its name.
func entryDial(e Entry, onConn func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
	return entryDialLive(e, onConn, nil)
}

func entryDialLive(e Entry, onConn func(net.Conn), entryPins *livePins) func(context.Context, string, string) (net.Conn, error) {
	u, err := url.Parse(e.URL)
	if err != nil || u.Hostname() == "" {
		return func(context.Context, string, string) (net.Conn, error) {
			return nil, hopError(true, "unreachable", err)
		}
	}
	var secure *tls.Config
	if e.FP != "" {
		if entryPins != nil {
			secure = livePinnedTLSConfig(entryPins.get)
		} else {
			secure = PinnedTLSConfig(e.FP, e.FPNext)
		}
	} else {
		secure = systemTLSConfig()
	}
	secure.ServerName = u.Hostname()
	secure.NextProtos = nil // CONNECT is HTTP/1.1: no ALPN, as for an https proxy
	secure.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	return connectDial(net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "443")), secure, "", true, onConn)
}

// entryHopError says where an attempt through an entry hub failed. The entry hub's own failures, the hub's identity
// and the hub's answers say so; anything else happened after the entry hub opened the tunnel, so between it and the
// hub, or at the hub.
func entryHopError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	// The entry hub's own failure, in its words without the request around them; its certificate error inside is not
	// the hub's. The hub's TLS runs inside the tunnel, so its failures never come wrapped in one.
	if pe, ok := errors.AsType[*proxyError](err); ok {
		return pe
	}
	if errors.Is(err, errPin) || isCertError(err) || errors.Is(err, errHubRejected) || websocket.CloseStatus(err) != -1 {
		return err
	}
	if _, ok := errors.AsType[*httpError](err); ok {
		return err
	}
	if _, ok := errors.AsType[*textError](err); ok {
		return err
	}
	return &proxyError{key: "link-errors.entry_hub_silent", cause: err}
}

// dialEntry races the entry hubs to the hub's tunnel address; streams then go through the entry hub that won.
func dialEntry(ctx context.Context, c *Config) (*link, error) {
	target, entries := entryRoute(c)
	if len(entries) == 0 {
		return nil, NewTextError("link-errors.no_candidates", nil)
	}
	l, ep, err := raceCandidates(ctx, entryCandidates(entries), true, nil, nil, func(ctx context.Context, ep Endpoint, ordinal int) (*link, error) {
		var local net.Addr
		hc := entryClient(c, entries[ordinal-1], func(raw net.Conn) { local = raw.LocalAddr() })
		defer hc.CloseIdleConnections()
		conn, err := controlSocket(ctx, hc, target, c.Token, KindEntry, ordinal)
		if err != nil {
			return nil, entryHopError(err)
		}
		return &link{conn: conn, local: addrOf(local), token: c.Token}, nil
	}, (*link).closeNow)
	if err != nil {
		return nil, err
	}
	l.pins.set(c.FP, c.FPNext)
	for _, e := range entries {
		if e.URL == ep.URL {
			if e.FP != "" {
				l.entryPins.set(e.FP, e.FPNext)
			}
			l.streams = entryClientLive(c, e, nil, &l.pins, &l.entryPins)
			break
		}
	}
	l.ep, l.baseURL, l.entry = Endpoint{URL: target, Kind: KindEntry}, target, ep.URL
	return l, nil
}
