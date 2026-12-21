package httpauth

import (
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// Who may reach the admin UI (docs/operations/admin.md "Access scope"). Forwarding headers can
// only narrow: when a proxy put them there, every address in them must be in scope as well.

// InterfacePrefix is one address of this machine with its prefix (a network it is on).
type InterfacePrefix = interfacePrefix

type interfacePrefix struct {
	Prefix netip.Prefix
	VPN    bool
}

func LocalInterfacePrefixes() []InterfacePrefix {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []InterfacePrefix
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			n, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			ones, _ := n.Mask.Size()
			if ip.Is4() && ones > 32 {
				ones -= 96
			}
			out = append(out, InterfacePrefix{Prefix: netip.PrefixFrom(ip, ones).Masked(), VPN: VPNInterface(iface.Name)})
		}
	}
	return out
}

// VPNInterface reports whether name is a VPN/tunnel interface by its prefix.
func VPNInterface(name string) bool {
	name = strings.ToLower(name)
	for _, prefix := range []string{"tailscale", "utun", "wg", "tun", "tap", "ppp", "ipsec"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// InContainer reports the well-known container markers.
func InContainer() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// AdminScope is the effective admin.access with networks parsed.
type AdminScope = adminScope

type adminScope struct {
	Access  string
	CIDRs   []netip.Prefix
	Trusted []netip.Prefix
	FromEnv bool
}

type ScopeError = scopeError

type scopeError struct{ Msg string }

func (e *scopeError) Error() string { return e.Msg }

func ScopeFrom(cfg AdminConfig) (AdminScope, error) {
	access := strings.TrimSpace(cfg.Access)
	if !ValidAccess(access) {
		return AdminScope{}, &ScopeError{Msg: "admin.access " + `"` + access + `"` + " is not loopback, lan, cidrs or any"}
	}
	if access == "" {
		access = AccessLAN
	}
	cidrs, err := ParseCIDRs(cfg.CIDRs)
	if err != nil {
		return AdminScope{}, &ScopeError{Msg: "admin.cidrs: " + err.Error()}
	}
	return AdminScope{Access: access, CIDRs: cidrs}, nil
}

func PrefixesContain(list []netip.Prefix, ip netip.Addr) bool {
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func ForwardedIP(s string) netip.Addr {
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone("")
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}
	}
	return ip.Unmap().WithZone("")
}

// RequestAddrs returns the connection address followed by every forwarding-header address.
func RequestAddrs(r *http.Request, remote netip.Addr) (addrs []netip.Addr, ok bool) {
	addrs = append(addrs, remote)
	add := func(s string) bool {
		ip := ForwardedIP(s)
		if !ip.IsValid() {
			return false
		}
		addrs = append(addrs, ip)
		return true
	}
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(v, ",") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			if !add(part) {
				return addrs, false
			}
		}
	}
	for _, v := range r.Header.Values("X-Real-Ip") {
		if strings.TrimSpace(v) != "" && !add(v) {
			return addrs, false
		}
	}
	for _, v := range r.Header.Values("Forwarded") {
		for _, element := range strings.Split(v, ",") {
			for _, pair := range strings.Split(element, ";") {
				k, val, found := strings.Cut(strings.TrimSpace(pair), "=")
				if found && strings.EqualFold(strings.TrimSpace(k), "for") && !add(val) {
					return addrs, false
				}
			}
		}
	}
	if len(addrs) == 1 {
		for _, k := range []string{"Via", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X-Forwarded-Server", "Forwarded"} {
			if r.Header.Get(k) != "" {
				return addrs, false
			}
		}
	}
	return addrs, true
}

// NarrowerAccess reports whether moving from→to only removes sources.
func NarrowerAccess(from, to AdminScope) bool {
	switch to.Access {
	case AccessLoopback:
		return true
	case AccessAny:
		return from.Access == AccessAny
	case AccessLAN:
		return from.Access == AccessLAN || from.Access == AccessAny
	case AccessCIDRs:
		switch from.Access {
		case AccessAny:
			return true
		case AccessCIDRs:
			for _, p := range to.CIDRs {
				covered := false
				for _, q := range from.CIDRs {
					if q.Bits() <= p.Bits() && q.Contains(p.Addr()) {
						covered = true
						break
					}
				}
				if !covered {
					return false
				}
			}
			return true
		}
	}
	return false
}

func CIDRStrings(cidrs []netip.Prefix) []string {
	out := make([]string, len(cidrs))
	for i, p := range cidrs {
		out[i] = p.String()
	}
	return out
}

func NonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ScopeDecider computes address scope from the machine's networks and container/gateway seams.
// It is a pure-ish stateful book: the prefix cache and gateway log throttle live here.
type ScopeDecider struct {
	mu  sync.Mutex
	now func() time.Time

	prefixes     func() []InterfacePrefix
	container    func() bool
	gateways     func() []netip.Addr
	loadPrefixes func() []InterfacePrefix
	fromPublic   func(*http.Request) bool
	remoteIP     func(*http.Request) netip.Addr
	logGateway   func(netip.Addr)

	ifCache       []InterfacePrefix
	ifCached      time.Time
	gatewayLogged time.Time
}

// ScopeDeps are the host-supplied seams. Nil seams use the real OS functions. The exported alias to the
// unexported record keeps the application package at zero app-exported-record while root constructs it by name.
type ScopeDeps = scopeDeps

type scopeDeps struct {
	Now        func() time.Time
	Prefixes   func() []InterfacePrefix // test override for the cached list
	Container  func() bool
	Gateways   func() []netip.Addr
	RemoteIP   func(*http.Request) netip.Addr
	FromPublic func(*http.Request) bool
	LogGateway func(netip.Addr)
}

// NewScopeDecider builds the decider.
func NewScopeDecider(d ScopeDeps) *ScopeDecider {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	s := &ScopeDecider{now: now, prefixes: d.Prefixes, container: d.Container, gateways: d.Gateways,
		remoteIP: d.RemoteIP, fromPublic: d.FromPublic, logGateway: d.LogGateway}
	s.loadPrefixes = LocalInterfacePrefixes
	return s
}

func (s *ScopeDecider) remote(r *http.Request) netip.Addr {
	if s.remoteIP != nil {
		return s.remoteIP(r)
	}
	return RemoteAddrIP(r.RemoteAddr)
}

func RemoteAddrIP(addr string) netip.Addr {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	ip, _ := netip.ParseAddr(addr)
	return ip.Unmap().WithZone("")
}

func (s *ScopeDecider) isContainer() bool {
	if s.container != nil {
		return s.container()
	}
	return InContainer()
}

func (s *ScopeDecider) gatewayList() []netip.Addr {
	if s.gateways != nil {
		return s.gateways()
	}
	return CachedContainerGateways()
}

// PrefixList is this machine's networks, cached at most 30s.
func (s *ScopeDecider) PrefixList() []InterfacePrefix {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ifCache == nil || s.now().Sub(s.ifCached) > linkRefresh {
		read := s.prefixes
		if read == nil {
			read = s.loadPrefixes
		}
		s.ifCache, s.ifCached = read(), s.now()
		if s.ifCache == nil {
			s.ifCache = []InterfacePrefix{}
		}
	}
	return s.ifCache
}

// SetPrefixes seeds the cache (tests).
func (s *ScopeDecider) SetPrefixes(p []InterfacePrefix) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ifCache = p
	s.ifCached = s.now()
}

func (s *ScopeDecider) isGateway(ip netip.Addr) bool {
	return slicesContainsAddr(s.gatewayList(), ip.Unmap().WithZone(""))
}

func slicesContainsAddr(list []netip.Addr, ip netip.Addr) bool {
	for _, a := range list {
		if a == ip {
			return true
		}
	}
	return false
}

func (s *ScopeDecider) onAdminLAN(ip netip.Addr) bool {
	if s.isContainer() {
		if s.isGateway(ip) {
			s.noteGateway(ip)
			return false
		}
		return ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	if ip.IsLinkLocalUnicast() {
		return true
	}
	for _, p := range s.PrefixList() {
		if !p.Prefix.Contains(ip) {
			continue
		}
		if ip.IsPrivate() {
			return true
		}
		if ip.Is6() && ip.IsGlobalUnicast() && p.Prefix.Bits() >= 64 && !p.VPN {
			return true
		}
	}
	return false
}

// OnAdminLAN is the exported wrapper used by the root adapter/white-box tests.
func (s *ScopeDecider) OnAdminLAN(ip netip.Addr) bool { return s.onAdminLAN(ip) }

func (s *ScopeDecider) noteGateway(ip netip.Addr) {
	s.mu.Lock()
	log := s.now().Sub(s.gatewayLogged) > 10*time.Minute
	if log {
		s.gatewayLogged = s.now()
	}
	s.mu.Unlock()
	if log && s.logGateway != nil {
		s.logGateway(ip)
	}
}

// NoteGateway is the exported wrapper for the root adapter/white-box tests.
func (s *ScopeDecider) NoteGateway(ip netip.Addr) { s.noteGateway(ip) }

// AddrInScope decides whether one address may reach the admin UI under scope.
func (s *ScopeDecider) AddrInScope(scope AdminScope, ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	switch scope.Access {
	case AccessLoopback:
		return false
	case AccessCIDRs:
		return PrefixesContain(scope.CIDRs, ip)
	default:
		return PrefixesContain(scope.Trusted, ip) || s.onAdminLAN(ip)
	}
}

func (s *ScopeDecider) addrsInScope(scope AdminScope, r *http.Request) bool {
	if s.fromPublic != nil && s.fromPublic(r) && scope.Access != AccessCIDRs {
		return false
	}
	addrs, ok := RequestAddrs(r, s.remote(r))
	if !ok {
		return false
	}
	for _, ip := range addrs {
		if !s.AddrInScope(scope, ip) {
			return false
		}
	}
	return true
}

// AddrsInScope is the exported wrapper for the root adapter/white-box tests.
func (s *ScopeDecider) AddrsInScope(scope AdminScope, r *http.Request) bool {
	return s.addrsInScope(scope, r)
}

// InScope decides whether the admin UI exists for this request at all.
func (s *ScopeDecider) InScope(scope AdminScope, r *http.Request) bool {
	if !s.remote(r).IsValid() {
		return false
	}
	if scope.Access == AccessAny && r.TLS != nil {
		return true
	}
	return s.addrsInScope(scope, r)
}

// CanSetup reports whether the source may set the first password.
func (s *ScopeDecider) CanSetup(scope AdminScope, r *http.Request) bool {
	return s.addrsInScope(scope, r)
}

// WouldAllow reports whether the request would enter under another scope.
func (s *ScopeDecider) WouldAllow(scope AdminScope, r *http.Request) bool {
	if scope.Access == AccessAny && r.TLS != nil {
		return true
	}
	return s.addrsInScope(scope, r)
}

// LANSource reports whether the immediate source is LAN (used for the shared public budget).
func (s *ScopeDecider) LANSource(scope AdminScope, r *http.Request) bool {
	if s.fromPublic != nil && s.fromPublic(r) {
		return false
	}
	return s.AddrInScope(scope, s.remote(r))
}
