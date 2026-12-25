package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Each way an IPv6 address carries an IPv4 address whose place in it is fixed.
func TestEmbeddedIPv4Forms(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"64:ff9b::7f00:1", "127.0.0.1"},                       // NAT64 well-known prefix
		{"2002:7f00:1::", "127.0.0.1"},                         // 6to4
		{"::127.0.0.1", "127.0.0.1"},                           // IPv4-compatible
		{"::ffff:0:127.0.0.1", "127.0.0.1"},                    // IPv4-translated
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", "192.0.2.45"}, // Teredo: the address is stored inverted
	} {
		got, ok := embeddedIPv4(net.ParseIP(c.in))
		if !ok || got.String() != c.want {
			t.Errorf("embeddedIPv4(%s) = %v, %v; want %s", c.in, got, ok, c.want)
		}
	}
	for _, in := range []string{
		"127.0.0.1",            // an IPv4 address is itself
		"::ffff:127.0.0.1",     // IPv4-mapped: net.IP reads it as the IPv4 address
		"64:ff9b:1::7f00:1",    // NAT64 local-use prefix: where the IPv4 address sits is not fixed
		"2001:4860:4860::8888", // an ordinary global address (not Teredo: bits 32 and 33 are not zero)
		"2606:4700::6810:85e5", // an ordinary global address
		"fd12:3456::5",         // a unique local address
		"fe80::1",              // link-local
	} {
		if got, ok := embeddedIPv4(net.ParseIP(in)); ok {
			t.Errorf("embeddedIPv4(%s) = %s; it carries nothing", in, got)
		}
	}
	// Byte-boundary neighbours of IPv4-compatible and IPv4-translated. They are not decoded, and since no class
	// refuses the address as it is, they are reachable: the 127.0.0.1 they seem to hold is not held.
	for _, in := range []string{
		"::1:7f00:1", "::ff00:7f00:1", "::ff01:7f00:1", // not IPv4-compatible: bytes 10 and 11 are not both zero
		"::feff:0:7f00:1", "::ffff:1:7f00:1", "::ffff:0:1:7f00:1", // not IPv4-translated
	} {
		if got, ok := embeddedIPv4(net.ParseIP(in)); ok {
			t.Errorf("embeddedIPv4(%s) = %s; it carries nothing", in, got)
		}
		if Unreachable(net.ParseIP(in)) {
			t.Errorf("Unreachable(%s) = true; it is no form that carries 127.0.0.1", in)
		}
	}
}

// An address no extension may reach, written as an IPv6 address carrying it, is refused as the IPv4 address is.
func TestUnreachableCarriedInIPv6(t *testing.T) {
	for _, c := range []struct{ v4, nat64, six2four, compat, translated, teredo string }{
		{"127.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::", "::7f00:1", "::ffff:0:7f00:1", "2001::80ff:fffe"},
		{"169.254.169.254", "64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::", "::a9fe:a9fe", "::ffff:0:a9fe:a9fe", "2001::5601:5601"},
		{"0.1.2.3", "64:ff9b::1:203", "2002:1:203::", "::1:203", "::ffff:0:1:203", "2001::fffe:fdfc"},
		{"168.63.129.16", "64:ff9b::a83f:8110", "2002:a83f:8110::", "::a83f:8110", "::ffff:0:a83f:8110", "2001::57c0:7eef"},
		{"100.100.100.200", "64:ff9b::6464:64c8", "2002:6464:64c8::", "::6464:64c8", "::ffff:0:6464:64c8", "2001::9b9b:9b37"},
		{"255.255.255.255", "64:ff9b::ffff:ffff", "2002:ffff:ffff::", "::ffff:ffff", "::ffff:0:ffff:ffff", "2001::"},
	} {
		for _, form := range []struct{ name, addr string }{
			{"NAT64 well-known", c.nat64}, {"6to4", c.six2four}, {"IPv4-compatible", c.compat},
			{"IPv4-translated", c.translated}, {"Teredo", c.teredo},
		} {
			if got := unreachableClass(net.ParseIP(c.v4)); got == "" {
				t.Fatalf("%s is not refused on its own", c.v4)
			}
			if !Unreachable(net.ParseIP(form.addr)) {
				t.Errorf("%s as %s (%s) is reachable; want refused like %s", c.v4, form.name, form.addr, c.v4)
			}
		}
	}
}

// A private LAN address stays reachable however it is written: nothing here is added to what is refused.
func TestCarriedPrivateLANStaysReachable(t *testing.T) {
	for _, ip := range []string{
		"10.0.0.5", "172.16.3.4", "192.168.1.20", "100.64.0.9",
		"64:ff9b::a00:5", "2002:ac10:304::", "::10.0.0.5", "::ffff:0:10.0.0.5",
		"64:ff9b::c0a8:114", "2002:c0a8:114::", "::192.168.1.20",
		"fd12:3456::5", "fd00:ec2::99",
	} {
		if Unreachable(net.ParseIP(ip)) {
			t.Errorf("Unreachable(%s) = true; a private LAN address is reachable", ip)
		}
	}
}

// The cloud metadata services outside the link-local range, each in either family.
func TestMetadataAddresses(t *testing.T) {
	for _, ip := range []string{
		"100.100.100.200", "168.63.129.16", "192.0.0.192",
		"fd00:ec2::254", "fd00:ec2::23", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:42::42",
		"fd00:a9fe:a9fe::1", "fd00:100::100:200",
		"::ffff:168.63.129.16", "64:ff9b::a83f:8110", "2001::57c0:7eef",
	} {
		if !Unreachable(net.ParseIP(ip)) {
			t.Errorf("Unreachable(%s) = false; a metadata service", ip)
		}
	}
	// Neighbours of the metadata addresses are ordinary addresses.
	for _, ip := range []string{"168.63.129.17", "100.100.100.201", "192.0.0.193", "fd00:ec2::253", "fd20:ce::253"} {
		if Unreachable(net.ParseIP(ip)) {
			t.Errorf("Unreachable(%s) = true; not a metadata service", ip)
		}
	}
}

// A refused settings address is reported by its class: the error the extension reads names the host only, never the
// address the name resolved to, and nothing is dialled.
func TestRefusalDoesNotLeakAddress(t *testing.T) {
	const selfIP = "198.51.100.57"
	var logs []string
	p := &Proxy{HubAddr: "127.0.0.1:18660",
		LocalAddrs: func() []net.IP { return []net.IP{net.ParseIP(selfIP)} },
		Resolve: func(_ context.Context, name string) ([]net.IP, error) {
			switch name {
			case "loop.example.com":
				return []net.IP{net.ParseIP("127.0.0.9")}, nil
			case "meta.example.com":
				return []net.IP{net.ParseIP("168.63.129.16")}, nil
			case "self.example.com":
				return []net.IP{net.ParseIP(selfIP)}, nil
			case "carried-self.example.com":
				return []net.IP{net.ParseIP("64:ff9b::c633:6439")}, nil
			}
			return nil, fmt.Errorf("unexpected name %s", name)
		},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			t.Errorf("dialled %s", addr)
			return nil, errors.New("unexpected dial")
		},
		Upstream: func(*url.URL) (*url.URL, error) { return nil, nil },
		Logf:     func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	}
	for _, host := range []string{"loop.example.com", "meta.example.com", "self.example.com", "carried-self.example.com"} {
		_, err := p.dialConfigured(context.Background(), host, "18660")
		if !errors.Is(err, errNotForSettings) {
			t.Fatalf("%s: %v", host, err)
		}
		msg := err.Error()
		if want := host + " " + errNotForSettings.Error(); msg != want {
			t.Errorf("%s: the error is %q; want %q (the host and the class only)", host, msg, want)
		}
	}
	if len(logs) != 4 {
		t.Fatalf("%d log lines, want one per refusal", len(logs))
	}
	for i, class := range []string{
		"a loopback address",
		"a metadata service",
		"the hub's or this proxy's port",
		"this machine at the hub's or this proxy's port, carried in an IPv6 address",
	} {
		if !strings.Contains(logs[i], class) {
			t.Errorf("log %d does not name the class %q: %s", i, class, logs[i])
		}
	}
}

// A private LAN address, alone or carried in an IPv6 address, is dialled at the address that was checked.
func TestPrivateLANDialledAsBefore(t *testing.T) {
	self := net.ParseIP("198.51.100.57")
	var dialled []string
	p := &Proxy{HubAddr: "127.0.0.1:18660",
		LocalAddrs: func() []net.IP { return []net.IP{self} },
		Resolve: func(_ context.Context, name string) ([]net.IP, error) {
			switch name {
			case "lan.example.com":
				return []net.IP{net.ParseIP("192.168.1.20")}, nil
			case "carried.example.com":
				return []net.IP{net.ParseIP("2002:c0a8:114::")}, nil
			case "self.example.com":
				return []net.IP{self}, nil
			case "carried-self.example.com":
				return []net.IP{net.ParseIP("2002:c633:6439::")}, nil
			}
			return nil, fmt.Errorf("unexpected name %s", name)
		},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialled = append(dialled, addr)
			a, b := net.Pipe()
			b.Close()
			return a, nil
		},
		Upstream: func(*url.URL) (*url.URL, error) { return nil, nil }}
	for _, host := range []string{"lan.example.com", "carried.example.com"} {
		c, err := p.dialConfigured(context.Background(), host, "443")
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		c.Close()
	}
	// The machine's own address at another port than the hub's is reached as before, carried or not.
	for _, host := range []string{"self.example.com", "carried-self.example.com"} {
		c, err := p.dialConfigured(context.Background(), host, "443")
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		c.Close()
	}
	wantDialled := []string{
		"192.168.1.20:443",
		"[2002:c0a8:114::]:443",
		"198.51.100.57:443",
		"[2002:c633:6439::]:443",
	}
	if !slices.Equal(dialled, wantDialled) {
		t.Errorf("dialled = %v; want %v", dialled, wantDialled)
	}
}

// The machine's own address at the hub's or this proxy's port is refused even when an IPv6 address carries it,
// across forSettings, literal dialOut/runtimeDial, and handler isSelfIP checks.
func TestSelfServiceCarriedInIPv6IsRefused(t *testing.T) {
	self := net.ParseIP("198.51.100.57")
	p := &Proxy{HubAddr: "127.0.0.1:18660",
		LocalAddrs: func() []net.IP { return []net.IP{self} },
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			a, b := net.Pipe()
			b.Close()
			return a, nil
		},
		Upstream: func(*url.URL) (*url.URL, error) { return nil, nil }}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	_, ownPort, err := net.SplitHostPort(p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{
		"198.51.100.57",
		"64:ff9b::c633:6439",
		"2002:c633:6439::",
		"::198.51.100.57",
		"::ffff:0:198.51.100.57",
		"2001::39cc:9bc6",
	} {
		for _, port := range []string{"18660", ownPort} {
			if p.forSettings(net.ParseIP(ip), port) {
				t.Errorf("forSettings(%s, %s) = true; it is this machine at the hub's or proxy's port", ip, port)
			}
			if c, err := p.dialOut(context.Background(), ip, port, Rule{}); !errors.Is(err, errInternal) {
				if c != nil {
					c.Close()
				}
				t.Errorf("dialOut(%s, %s) = %v; want errInternal", ip, port, err)
			}
			if c, err := p.runtimeDial(context.Background(), ip, port, false); !errors.Is(err, errInternal) {
				if c != nil {
					c.Close()
				}
				t.Errorf("runtimeDial(%s, %s, false) = %v; want errInternal", ip, port, err)
			}
		}
		if !p.forSettings(net.ParseIP(ip), "443") {
			t.Errorf("forSettings(%s, 443) = false; not the hub's nor this proxy's port", ip)
		}
		if c, err := p.dialOut(context.Background(), ip, "443", Rule{}); err != nil {
			t.Errorf("dialOut(%s, 443) = %v; want allowed on non-hub port", ip, err)
		} else {
			c.Close()
		}
	}
	for _, ip := range []string{"64:ff9b::7f00:1", "2002:7f00:1::", "::127.0.0.1", "::ffff:0:127.0.0.1", "2001::80ff:fffe"} {
		if !isSelfIP(ip) {
			t.Errorf("isSelfIP(%s) = false; carries loopback", ip)
		}
		for _, port := range []string{"18660", ownPort} {
			if c, err := p.dialOut(context.Background(), ip, port, Rule{}); !errors.Is(err, errInternal) {
				if c != nil {
					c.Close()
				}
				t.Errorf("dialOut(%s, %s) = %v; want errInternal", ip, port, err)
			}
			if c, err := p.runtimeDial(context.Background(), ip, port, false); !errors.Is(err, errInternal) {
				if c != nil {
					c.Close()
				}
				t.Errorf("runtimeDial(%s, %s, false) = %v; want errInternal", ip, port, err)
			}
		}
	}
	for _, ip := range []string{"64:ff9b::a00:5", "2002:c0a8:114::", "::1:7f00:1", "fd12:3456::5"} {
		if isSelfIP(ip) {
			t.Errorf("isSelfIP(%s) = true; not loopback or unspecified", ip)
		}
	}
	if !p.forSettings(net.ParseIP("64:ff9b::c633:6438"), "18660") {
		t.Error("forSettings refused another machine's address at the hub's port")
	}
}
