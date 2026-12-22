package voice

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// credential is the provider's Bearer credential: its Key, the secret set in the extension's settings. None is
// allowed. (The built-in's key_file and key_command were hub.json's only; the package has no hub.json source.)
func (p *Provider) credential(context.Context) (string, error) {
	return p.Key, nil
}

// httpClient reaches the provider. GET /models, GET /voices and the session's WebSocket use it. An upgraded WebSocket
// is taken out of the pool. (The built-in could dial through an SSH machine, hub.json's only; the package cannot.)
func (p *Provider) httpClient() *http.Client {
	return directClient
}

// directClient reaches providers: HTTPS through dialTLS; plain HTTP, and HTTPS through a proxy
// set in the environment, as Go's default transport does. One shared pool.
var directClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	DialTLSContext:        dialTLS,
	MaxIdleConns:          100,
	IdleConnTimeout:       90 * time.Second,
	ExpectContinueTimeout: time.Second,
}}

// How long one address of an upstream gets for TCP and the TLS handshake before the next is tried, and the last one
// (so a slow host with a single address is not cut short). Variables so tests can shorten them.
var (
	tlsAddrBudget = 4 * time.Second
	tlsLastBudget = 15 * time.Second
)

// lookupUpstream resolves an upstream's host to the addresses to dial (ip:port), in the resolver's order. A variable
// so tests can point a name at local listeners.
var lookupUpstream = func(ctx context.Context, host, port string) ([]string, error) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	addrs := make([]string, len(ips))
	for i, ip := range ips {
		addrs[i] = net.JoinHostPort(ip.Unmap().String(), port)
	}
	return addrs, nil
}

// upstreamRoots verifies upstream certificates: nil is the system's pool. Tests trust their own server.
var upstreamRoots *x509.CertPool

// lastGood is, per host:port, the address whose handshake last completed: tried first next time.
var lastGood sync.Map

// dialTLS opens a TLS connection to addr (host:port) address by address: the first whose TLS handshake completes in
// time wins (docs/lessons/voice.md "An address that accepts TCP but never answers TLS"). Go's dialer falls back only
// when TCP fails, and orders a ULA IPv6 address after IPv4: when the IPv4 address takes the connection but never
// answers TLS, a working IPv6 address was never tried. ALPN offers only http/1.1, which the WebSocket upgrade needs.
func dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs := []string{addr}
	if _, err := netip.ParseAddr(host); err != nil {
		if addrs, err = lookupUpstream(ctx, host, port); err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("%s: no addresses", host)
		}
		if last, ok := lastGood.Load(addr); ok {
			addrs = moveFirst(addrs, last.(string))
		}
	}
	conf := &tls.Config{ServerName: host, NextProtos: []string{"http/1.1"}, RootCAs: upstreamRoots}
	failed := make([]string, 0, len(addrs))
	for i, a := range addrs {
		budget := tlsAddrBudget
		if i == len(addrs)-1 {
			budget = tlsLastBudget
		}
		conn, err := handshake(ctx, network, a, conf, budget)
		if err == nil {
			lastGood.Store(addr, a)
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("TLS to %s: %w", addr, ctx.Err())
		}
		failed = append(failed, a+": "+err.Error())
	}
	lastGood.Delete(addr)
	return nil, fmt.Errorf("TLS to %s failed on every address: %s", addr, strings.Join(failed, "; "))
}

// handshake connects to addr and completes TLS within budget.
func handshake(ctx context.Context, network, addr string, conf *tls.Config, budget time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	raw, err := (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("no connection within %s", budget)
		}
		var op *net.OpError
		if errors.As(err, &op) {
			err = op.Err
		}
		return nil, err
	}
	conn := tls.Client(raw, conf)
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("no TLS handshake within %s", budget)
		}
		return nil, fmt.Errorf("TLS handshake: %w", err)
	}
	return conn, nil
}

// moveFirst returns addrs with a moved to the front, if it is there.
func moveFirst(addrs []string, a string) []string {
	i := slices.Index(addrs, a)
	if i <= 0 {
		return addrs
	}
	out := append([]string{a}, addrs[:i]...)
	return append(out, addrs[i+1:]...)
}

var errNoProvider = errors.New("no such provider")

// errNoUpstream: no upstream is set up yet (Config.Setup says what is missing).
var errNoUpstream = errors.New("no realtime voice service is set up")
