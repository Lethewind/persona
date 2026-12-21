package hub

import (
	"net/http"
	"net/netip"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Access-scope rules live in hub/httpauth/admin_access.go. The root keeps the adminScope adapter, the ifacePrefix
// white-box seam shape and the Hub methods the ~30 call sites and white-box tests use; the live books are the
// h.admin.core component. The fixture-free pure wrappers moved with their table tests into httpauth (phase 2a, #34788).

// ifacePrefix stays the root white-box seam shape with lowercase fields so existing test composites
// ({prefix: …, vpn: …}) compile unchanged; the adapter converts to httpauth.InterfacePrefix.
type ifacePrefix struct {
	prefix netip.Prefix
	vpn    bool
}

func inContainer() bool { return httpauth.InContainer() }

func forwardedIP(s string) netip.Addr { return httpauth.ForwardedIP(s) }

func scopeToHTTP(s adminScope) httpauth.AdminScope {
	return httpauth.AdminScope{Access: s.access, CIDRs: s.cidrs, Trusted: s.trusted, FromEnv: s.fromEnv}
}

func (h *Hub) adminContainer() bool {
	if h.admin.container != nil {
		return h.admin.container()
	}
	return httpauth.InContainer()
}

func (h *Hub) adminPrefixes() []ifacePrefix {
	in := h.adminCore().ScopeDecider().PrefixList()
	out := make([]ifacePrefix, len(in))
	for i, p := range in {
		out[i] = ifacePrefix{prefix: p.Prefix, vpn: p.VPN}
	}
	return out
}

func (h *Hub) onAdminLAN(ip netip.Addr) bool {
	return h.adminCore().ScopeDecider().OnAdminLAN(ip)
}

func (h *Hub) addrInScope(scope adminScope, ip netip.Addr) bool {
	return h.adminCore().AddrInScope(scopeToHTTP(scope), ip)
}

func (h *Hub) noteGatewayRefused(ip netip.Addr) {
	h.adminCore().ScopeDecider().NoteGateway(ip)
}

func (h *Hub) adminInScope(r *http.Request) bool { return h.adminCore().InScope(r) }

func (h *Hub) addrsInScope(scope adminScope, r *http.Request) bool {
	return h.adminCore().ScopeDecider().AddrsInScope(scopeToHTTP(scope), r)
}

func (h *Hub) adminCanSetup(r *http.Request) bool { return h.adminCore().CanSetup(r) }

func (h *Hub) adminWouldAllow(r *http.Request, scope adminScope) bool {
	return h.adminCore().WouldAllow(r, scopeToHTTP(scope))
}
