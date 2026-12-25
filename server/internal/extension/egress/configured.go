package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
)

// errNotForSettings: an address in an extension's settings that leads to this machine, a link-local or metadata
// address, or the hub's own listener (#5906).
var errNotForSettings = errors.New("is this machine, a link-local or metadata address, or the hub itself")

// metadataIPs are cloud metadata services outside the link-local range (the usual one is link-local already).
var metadataIPs = []string{
	"100.100.100.200",    // Alibaba Cloud
	"168.63.129.16",      // Azure WireServer / host agent endpoint
	"192.0.0.192",        // Oracle Cloud Infrastructure Classic
	"fd00:ec2::254",      // AWS instance metadata
	"fd00:ec2::23",       // AWS EKS Pod Identity
	"fd20:ce::254",       // Google Cloud, IPv6-only instances
	"fd00:c1::a9fe:a9fe", // Oracle Cloud Infrastructure IPv6
	"fd00:42::42",        // Scaleway IPv6
	"fd00:a9fe:a9fe::1",  // Akamai / Linode IPv6
	"fd00:100::100:200",  // Alibaba Cloud IPv6
}

// dialConfigured reaches an address an extension's settings name: resolved here, every address checked, and the one
// dialled is the one checked (a name that resolves again to somewhere else is not followed). Through the hub's
// upstream proxy when it has one, after the same check, each attempt a CONNECT to one checked address: the proxy
// never sees the name, so it cannot resolve it again to an address the check refused (#3121).
func (p *Proxy) dialConfigured(ctx context.Context, host, port string) (net.Conn, error) {
	target := net.JoinHostPort(host, port)
	upstream := p.Upstream
	if upstream == nil {
		upstream = fromEnvironment
	}
	up, err := upstream(&url.URL{Scheme: "https", Host: target})
	if err != nil {
		return nil, err
	}
	ips, err := p.resolveForRoute(ctx, host, up)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !p.forSettings(ip, port) {
			// The name and the class of address only, never the address itself: what a name resolves to inside
			// the hub's network is not the extension's to learn (the hub's log keeps the class).
			p.logf("egress: %s refuses an address its settings name (%s)", host, p.refusalClass(ip, port))
			return nil, fmt.Errorf("%s %w", host, errNotForSettings) // one bad answer refuses the name
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s: no address", host)
	}
	key := connectKey{host: host, port: port, upstream: upstreamEndpoint(up)}
	return p.dialResolved(ctx, key, ips, p.dialAttemptFor(up))
}

// resolveAll is host's addresses (itself, for an IP).
func (p *Proxy) resolveAll(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if p.Resolve != nil {
		return p.Resolve(ctx, host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, err
}

// Unreachable says whether ip is one no extension is let reach by an address its settings name or its owner allowed:
// invalid IP, loopback, link-local, unspecified/0.0.0.0/8, multicast, limited broadcast or a metadata service, in
// either family, including such an IPv4 address carried in an IPv6 one (embeddedIPv4). Private LAN addresses are
// reachable, however they are written.
func Unreachable(ip net.IP) bool {
	if unreachableClass(ip) != "" {
		return true
	}
	if v4, ok := embeddedIPv4(ip); ok {
		return unreachableClass(v4) != ""
	}
	return false
}

// embeddedIPv4 gives the IPv4 address an IPv6 address carries, in the forms whose layout is fixed: the NAT64
// well-known prefix (64:ff9b::/96), 6to4 (2002::/16), Teredo (2001::/32), IPv4-compatible (::/96) and
// IPv4-translated (::ffff:0:0:0/96). Not IPv4-mapped addresses: net.IP reads those as the IPv4 address itself.
// Not the NAT64 local-use prefix (64:ff9b:1::/48): where the IPv4 address sits in it cannot be told from the
// address, and guessing would refuse ordinary IPv6 destinations.
func embeddedIPv4(ip net.IP) (net.IP, bool) {
	b := ip.To16()
	if b == nil || ip.To4() != nil {
		return nil, false
	}
	last := net.IP(append([]byte(nil), b[12:16]...))
	if b[0] == 0x20 && b[1] == 0x02 { // 6to4: the IPv4 address is bits 16 to 48
		return net.IP(append([]byte(nil), b[2:6]...)), true
	}
	if b[0] == 0x20 && b[1] == 0x01 && isZero(b[2:4]) { // Teredo: the client's IPv4 address, inverted, is the last 32 bits
		return inverted(b[12:16]), true
	}
	if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && isZero(b[4:12]) { // NAT64 well-known
		return last, true
	}
	if isZero(b[0:12]) { // IPv4-compatible (::/96): nothing may stand before the IPv4 address
		return last, true
	}
	if isZero(b[0:8]) && b[8] == 0xff && b[9] == 0xff && b[10] == 0x00 && b[11] == 0x00 { // IPv4-translated
		return last, true
	}
	return nil, false
}

func isZero(b []byte) bool {
	return bytes.Equal(b, make([]byte, len(b)))
}

func inverted(b []byte) net.IP {
	out := make([]byte, 4)
	for i, v := range b {
		out[i] = ^v
	}
	return out
}

// unreachableClass names the class of an address Unreachable refuses, or "" for one that may be dialled. A class,
// never the address itself: it is written to the extension's log too.
func unreachableClass(ip net.IP) string {
	if ip.To16() == nil {
		return "an invalid address"
	}
	if ip.IsLoopback() {
		return "a loopback address"
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return "a link-local address"
	}
	if ip.IsUnspecified() {
		return "an unspecified address"
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return "an unspecified address"
	}
	if ip.IsMulticast() {
		return "a multicast address"
	}
	if ip.Equal(net.IPv4bcast) {
		return "the broadcast address"
	}
	if slices.ContainsFunc(metadataIPs, func(m string) bool { return net.ParseIP(m).Equal(ip) }) {
		return "a metadata service"
	}
	return ""
}

// refusalClass says why forSettings refuses ip at port, as a class of address (never the address itself).
func (p *Proxy) refusalClass(ip net.IP, port string) string {
	if c := unreachableClass(ip); c != "" {
		return c
	}
	if v4, ok := embeddedIPv4(ip); ok {
		if c := unreachableClass(v4); c != "" {
			return c + " carried in an IPv6 address"
		}
		if p.isSelfService(v4, port) {
			return "this machine at the hub's or this proxy's port, carried in an IPv6 address"
		}
	}
	return "this machine at the hub's or this proxy's port"
}

// isSelfDirect reports whether ip itself is a loopback or unspecified/0.0.0.0/8 address.
func isSelfDirect(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return true
	}
	return false
}

// isSelfService reports whether ip:port targets this machine's own hub or
// egress-proxy listener, including when an IPv6 address carries such an IPv4
// address. Unspecified/0.0.0.0/8 addresses are included because dialing them
// connects to loopback on Linux. Fails closed if interface addresses cannot be
// listed.
func (p *Proxy) isSelfService(ip net.IP, port string) bool {
	if !p.hubPort(port) && !p.ownPort(port) {
		return false
	}
	if isSelfDirect(ip) {
		return true
	}
	v4, hasEmbedded := embeddedIPv4(ip)
	if hasEmbedded && isSelfDirect(v4) {
		return true
	}
	var addrs []net.IP
	if p.LocalAddrs != nil {
		addrs = p.LocalAddrs()
	} else {
		var err error
		addrs, err = machineAddrs()
		if err != nil {
			return true
		}
	}
	if slices.ContainsFunc(addrs, ip.Equal) {
		return true
	}
	return hasEmbedded && slices.ContainsFunc(addrs, v4.Equal)
}

// forSettings says whether an address from an extension's settings (or one its owner allowed) may be dialled at port:
// not Unreachable, and not this machine's own address at the hub's or this proxy's port, the IPv4 address an IPv6
// one carries included.
func (p *Proxy) forSettings(ip net.IP, port string) bool {
	return !Unreachable(ip) && !p.isSelfService(ip, port)
}

// machineAddrs are this machine's own addresses.
func machineAddrs() ([]net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP)
		}
	}
	return out, nil
}
