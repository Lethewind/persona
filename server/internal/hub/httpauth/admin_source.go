package httpauth

import (
	"net/http"
	"net/netip"
	"strings"
)

// SourceKey is the per-source rate-limit key, mirroring the hub root's authSourceKey: only the
// immediate loopback proxy can vouch for the last XFF address; keep the peer in the key.
func SourceKey(r *http.Request, ip netip.Addr) string {
	peer := AddressKey(ip)
	if ip.IsLoopback() {
		peer = ip.String()
		values := r.Header.Values("X-Forwarded-For")
		if len(values) != 0 {
			last := values[len(values)-1]
			if comma := strings.LastIndexByte(last, ','); comma >= 0 {
				last = last[comma+1:]
			}
			if client := ForwardedIP(last); client.IsValid() {
				return peer + "|" + AddressKey(client)
			}
		}
	}
	return peer
}

// AddressKey is the /64 (IPv6) or literal (IPv4) budget bucket.
func AddressKey(ip netip.Addr) string {
	if !ip.IsValid() {
		return "unknown"
	}
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// MaskedSource is the /24 (IPv4) or /64 (IPv6) source used in admin logs.
func MaskedSourceAddr(ip netip.Addr) string {
	if !ip.IsValid() {
		return "unknown"
	}
	bits := 64
	if ip.Is4() {
		bits = 24
	}
	return netip.PrefixFrom(ip, bits).Masked().String()
}

func maskedSourceAddr(r *http.Request) string {
	// The component's Host supplies RemoteIP; callers that have only the request use this helper
	// with the connection address parsed directly.
	return MaskedSourceAddr(RemoteAddrIP(r.RemoteAddr))
}
