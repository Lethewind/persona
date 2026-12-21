package hub

import (
	"net/netip"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Container-gateway parsing lives in hub/httpauth/admin_gateway.go. The root keeps the h.admin.gateways seam
// binding and the Hub method the ingress/gate call sites use. The old lowercase pure wrappers were zero-call
// after the fixture-free gateway test converged into httpauth (phase 2a, #34788).

func (h *Hub) adminGateway(ip netip.Addr) bool {
	if h.admin.gateways != nil {
		return slicesContainsAddr(h.admin.gateways(), ip.Unmap().WithZone(""))
	}
	return httpauth.ContainerGateway(ip, nil)
}

func slicesContainsAddr(list []netip.Addr, ip netip.Addr) bool {
	for _, a := range list {
		if a == ip {
			return true
		}
	}
	return false
}
