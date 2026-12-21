package httpauth

import (
	"encoding/hex"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A container's gateway is not a LAN client. Docker's userland proxy (docker-proxy) hands a
// container every connection it relays from the bridge's gateway address (172.x.0.1): the host's
// own, Docker Desktop's and OrbStack's (all of them), and on Linux the IPv6 ones when Docker's
// IPv6 is off. That address is private, so without this a request from the internet would count as
// the LAN (docs/operations/admin.md "Docker bridge network").

// ContainerGateway reports whether ip is a gateway of the container this hub runs in: the
// default routes' next hops and the first address of every network the container is on. Outside a
// container it is always false.
func ContainerGateway(ip netip.Addr, gateways func() []netip.Addr) bool {
	if gateways != nil {
		return slices.Contains(gateways(), ip.Unmap().WithZone(""))
	}
	if !InContainer() {
		return false
	}
	return slices.Contains(CachedContainerGateways(), ip.Unmap().WithZone(""))
}

var gatewayCache struct {
	sync.Mutex
	list []netip.Addr
	at   time.Time
}

func CachedContainerGateways() []netip.Addr {
	gatewayCache.Lock()
	defer gatewayCache.Unlock()
	if gatewayCache.list == nil || time.Since(gatewayCache.at) > linkRefresh {
		v4, _ := os.ReadFile("/proc/net/route")
		v6, _ := os.ReadFile("/proc/net/ipv6_route")
		var prefixes []netip.Prefix
		for _, p := range LocalInterfacePrefixes() {
			prefixes = append(prefixes, p.Prefix)
		}
		gatewayCache.list, gatewayCache.at = ContainerGateways(string(v4), string(v6), prefixes), time.Now()
	}
	return gatewayCache.list
}

const linkRefresh = 30 * time.Second

// ContainerGateways reads the default routes' next hops from /proc/net/route and
// /proc/net/ipv6_route, and adds the first address of each prefix (a network's .1, Docker's
// gateway by default; the only source when /proc is not readable). Never nil.
func ContainerGateways(route, route6 string, prefixes []netip.Prefix) []netip.Addr {
	out := []netip.Addr{}
	add := func(a netip.Addr) {
		if a.IsValid() && !a.IsUnspecified() && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, line := range strings.Split(route, "\n") {
		// Iface Destination Gateway Flags …, addresses in little-endian hex.
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		b, herr := hex.DecodeString(f[2])
		if err != nil || herr != nil || len(b) != 4 || flags&0x2 == 0 { // RTF_GATEWAY
			continue
		}
		add(netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]}))
	}
	for _, line := range strings.Split(route6, "\n") {
		// dest dest_len src src_len next_hop metric refcnt use flags iface, addresses in hex.
		f := strings.Fields(line)
		if len(f) < 10 || f[1] != "00" || strings.Trim(f[0], "0") != "" {
			continue
		}
		flags, err := strconv.ParseUint(f[8], 16, 32)
		b, herr := hex.DecodeString(f[4])
		if err != nil || herr != nil || len(b) != 16 || flags&0x2 == 0 {
			continue
		}
		add(netip.AddrFrom16([16]byte(b)))
	}
	for _, p := range prefixes {
		p = p.Masked()
		if p.Addr().IsLoopback() || p.Addr().IsLinkLocalUnicast() || p.Bits() >= p.Addr().BitLen()-1 {
			continue
		}
		add(p.Addr().Next())
	}
	return out
}
