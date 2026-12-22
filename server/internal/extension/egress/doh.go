package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	dohTimeout   = 5 * time.Second
	dohMost      = 64 << 10
	dohCacheFor  = time.Minute
	dohCacheMost = 256
)

type dohKey struct {
	host     string
	service  string
	upstream string
}

type dohEntry struct {
	ips   []net.IP
	until time.Time
}

// resolveForRoute resolves host for the selected route. When an upstream proxy
// is active and DoH is configured, it queries the JSON DoH endpoint through that
// upstream proxy so poisoned local DNS cannot break upstream CONNECT pinning
// (#36332), while callers still validate every returned IP with forSettings.
func (p *Proxy) resolveForRoute(ctx context.Context, host string, up *url.URL) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if up == nil || p.DoH == nil {
		return p.resolveAll(ctx, host)
	}
	service := strings.TrimSpace(p.DoH())
	if service == "" {
		return p.resolveAll(ctx, host)
	}
	u, err := url.Parse(service)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return nil, fmt.Errorf("DNS-over-HTTPS service %q is not an http(s) address", service)
	}
	// Avoid recursion when resolving the DoH service's own hostname.
	if strings.EqualFold(strings.TrimSuffix(host, "."), strings.TrimSuffix(u.Hostname(), ".")) {
		return p.resolveAll(ctx, host)
	}
	return p.resolveViaDoH(ctx, host, service, up)
}

func (p *Proxy) resolveViaDoH(ctx context.Context, host, service string, up *url.URL) ([]net.IP, error) {
	key := dohKey{
		host:     strings.ToLower(host),
		service:  service,
		upstream: upstreamEndpoint(up),
	}
	now := time.Now()
	p.dohMu.Lock()
	if e, ok := p.dohCache[key]; ok && now.Before(e.until) {
		ips := append([]net.IP(nil), e.ips...)
		p.dohMu.Unlock()
		return ips, nil
	}
	p.dohMu.Unlock()

	client := p.dohClientFor(up)
	defer client.CloseIdleConnections()
	var ips []net.IP
	var last error
	for _, kind := range []int{1, 28} { // A, AAAA
		got, err := dohQuery(ctx, client, service, host, kind)
		if err != nil {
			last = err
			continue
		}
		ips = append(ips, got...)
	}
	if len(ips) == 0 {
		if last == nil {
			last = errors.New("no address")
		}
		return nil, fmt.Errorf("DNS-over-HTTPS lookup for %s via upstream %s failed: %w", host, upstreamEndpoint(up), last)
	}

	p.dohMu.Lock()
	if p.dohCache == nil {
		p.dohCache = make(map[dohKey]dohEntry)
	}
	if len(p.dohCache) >= dohCacheMost {
		clear(p.dohCache)
	}
	p.dohCache[key] = dohEntry{ips: append([]net.IP(nil), ips...), until: time.Now().Add(dohCacheFor)}
	p.dohMu.Unlock()
	return ips, nil
}

func (p *Proxy) dohClientFor(up *url.URL) *http.Client {
	tr := &http.Transport{
		Proxy: http.ProxyURL(up),
	}
	if p.Dial != nil {
		tr.DialContext = p.Dial
	}
	return &http.Client{
		Timeout:   dohTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func dohQuery(ctx context.Context, client *http.Client, service, host string, kind int) ([]net.IP, error) {
	u, err := url.Parse(service)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("name", host)
	q.Set("type", fmt.Sprint(kind))
	u.RawQuery = q.Encode()

	qctx, cancel := context.WithTimeout(ctx, dohTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(qctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/dns-json")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DNS-over-HTTPS answered %d", res.StatusCode)
	}
	var answer struct {
		Status int
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, dohMost)).Decode(&answer); err != nil {
		return nil, fmt.Errorf("DNS-over-HTTPS answer: %w", err)
	}
	if answer.Status != 0 {
		return nil, fmt.Errorf("DNS-over-HTTPS status %d", answer.Status)
	}
	var out []net.IP
	for _, a := range answer.Answer {
		if a.Type != kind {
			continue
		}
		addr, err := netip.ParseAddr(strings.TrimSpace(a.Data))
		if err != nil {
			continue
		}
		out = append(out, net.IP(addr.Unmap().AsSlice()))
	}
	return out, nil
}
