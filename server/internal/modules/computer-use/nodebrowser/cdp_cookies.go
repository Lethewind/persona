package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxExportSites = 100
	cookieBatchMax = 200
)

// cdpFullCookie is the wire shape returned by CDP Storage.getCookies / Network.getAllCookies.
type cdpFullCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	Session  bool    `json:"session"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	SameSite string  `json:"sameSite"`
}

func isStrictDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		ch := label[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if !isAlphaNum && !(ch == '-' && i > 0 && i < len(label)-1) {
			return false
		}
	}
	return true
}

// validateExportSites enforces strict registrable-domain validation on browser.cookies.export.
// Fails closed if any entry is empty, malformed, contains wildcards/control chars/ports/paths, or is a bare public suffix.
func validateExportSites(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("browser.cookies.export: at least one site is required")
	}
	if len(in) > maxExportSites {
		return nil, fmt.Errorf("browser.cookies.export: at most %d sites may be exported at once", maxExportSites)
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return nil, fmt.Errorf("browser.cookies.export: invalid site %q", raw)
		}
		for i := 0; i < len(raw); i++ {
			if raw[i] < 0x20 || raw[i] == 0x7f {
				return nil, fmt.Errorf("browser.cookies.export: invalid control character in site %q", raw)
			}
		}
		if strings.HasPrefix(raw, "..") || strings.HasSuffix(raw, ".") {
			return nil, fmt.Errorf("browser.cookies.export: invalid site %q", raw)
		}
		host := strings.ToLower(strings.TrimPrefix(raw, "."))
		if host == "" || len(host) > 253 || strings.Contains(host, "..") {
			return nil, fmt.Errorf("browser.cookies.export: invalid site %q", raw)
		}
		labels := strings.Split(host, ".")
		if len(labels) < 2 {
			return nil, fmt.Errorf("browser.cookies.export: site %q must be a registrable domain", raw)
		}
		for _, lbl := range labels {
			if !isStrictDNSLabel(lbl) {
				return nil, fmt.Errorf("browser.cookies.export: invalid domain label in site %q", raw)
			}
		}
		reg, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err != nil || reg == "" {
			return nil, fmt.Errorf("browser.cookies.export: site %q is a public suffix or not registrable", raw)
		}
		if !slices.Contains(out, reg) {
			out = append(out, reg)
		}
	}
	return out, nil
}

func rawCookiesOf(all []cdpFullCookie) []rawCookie {
	out := make([]rawCookie, 0, len(all))
	for _, c := range all {
		if strings.TrimSpace(c.Domain) == "" {
			continue
		}
		path := c.Path
		if path == "" {
			path = "/"
		}
		out = append(out, rawCookie{
			Name:    c.Name,
			Domain:  c.Domain,
			Path:    path,
			Expires: c.Expires,
			Session: c.Session,
		})
	}
	return out
}

// filterExportCookies selects non-expired cookies matching any requested registrable site.
// Never logs values. Refuses empty site lists via the caller.
func filterExportCookies(all []cdpFullCookie, sites []string, now time.Time) []proto.BrowserCookie {
	wanted := map[string]bool{}
	for _, s := range sites {
		if reg := siteOf(s); reg != "" {
			wanted[reg] = true
		}
	}
	out := make([]proto.BrowserCookie, 0)
	nowUnix := float64(now.Unix())
	for _, c := range all {
		if len(out) >= maxImport {
			break
		}
		if c.Name == "" || strings.TrimSpace(c.Domain) == "" {
			continue
		}
		if !c.Session && c.Expires > 0 && c.Expires < nowUnix {
			continue
		}
		if !wanted[siteOf(c.Domain)] {
			continue
		}
		path := c.Path
		if path == "" || !strings.HasPrefix(path, "/") {
			path = "/"
		}
		var expires float64
		if !c.Session && c.Expires > 0 {
			expires = c.Expires
		}
		out = append(out, proto.BrowserCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     path,
			Expires:  expires,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			SameSite: c.SameSite,
			HostOnly: !strings.HasPrefix(c.Domain, "."),
		})
	}
	return out
}

// withEphemeralCDPTab creates a temporary about:blank target, runs fn on its attached CDP session, and unconditionally
// closes the target afterwards.
func withEphemeralCDPTab(ctx context.Context, client *cdpClient, fn func(tabSID string) error) error {
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := client.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		return err
	}
	if created.TargetID == "" {
		return errors.New("create ephemeral cookie tab: empty targetId")
	}
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cleanCancel()
		_ = client.call(cleanCtx, "", "Target.closeTarget", map[string]any{"targetId": created.TargetID}, nil)
	}()
	var attach struct {
		SessionID string `json:"sessionId"`
	}
	if err := client.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attach); err != nil {
		return err
	}
	return fn(attach.SessionID)
}

func cdpGetAllCookies(ctx context.Context, client *cdpClient) ([]cdpFullCookie, error) {
	var resp struct {
		Cookies []cdpFullCookie `json:"cookies"`
	}
	if err := client.call(ctx, "", "Storage.getCookies", map[string]any{}, &resp); err == nil {
		return resp.Cookies, nil
	}
	err := withEphemeralCDPTab(ctx, client, func(tabSID string) error {
		return client.call(ctx, tabSID, "Network.getAllCookies", map[string]any{}, &resp)
	})
	if err != nil {
		return nil, errors.New("could not read cookies from local Chromium CDP")
	}
	return resp.Cookies, nil
}

func cdpSetCookies(ctx context.Context, client *cdpClient, cookies []cdpCookie) error {
	for i := 0; i < len(cookies); i += cookieBatchMax {
		end := min(i+cookieBatchMax, len(cookies))
		batch := cookies[i:end]
		if err := client.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": batch}, nil); err != nil {
			// Fallback to Network.setCookies on an ephemeral about:blank tab.
			if tabErr := withEphemeralCDPTab(ctx, client, func(tabSID string) error {
				return client.call(ctx, tabSID, "Network.setCookies", map[string]any{"cookies": batch}, nil)
			}); tabErr != nil {
				// Never pass raw CDP errors back: they may echo cookie attributes or values.
				cookieLog("browser cookies: Linux CDP setCookies failed for batch of %d", len(batch))
				return errors.New("could not import cookies into local Chromium CDP")
			}
		}
	}
	return nil
}

func cdpClearCookies(ctx context.Context, client *cdpClient, sites []string, clearAll bool) (int, error) {
	before, err := cdpGetAllCookies(ctx, client)
	if err != nil {
		return 0, err
	}
	if clearAll {
		if err := client.call(ctx, "", "Storage.clearCookies", map[string]any{}, nil); err == nil {
			return len(before), nil
		}
		removed := 0
		err := withEphemeralCDPTab(ctx, client, func(tabSID string) error {
			for _, c := range before {
				if c.Domain == "" {
					continue
				}
				path := c.Path
				if path == "" {
					path = "/"
				}
				if delErr := client.call(ctx, tabSID, "Network.deleteCookies", map[string]any{
					"name":   c.Name,
					"domain": c.Domain,
					"path":   path,
				}, nil); delErr != nil {
					return delErr
				}
				removed++
			}
			return nil
		})
		if err != nil {
			cookieLog("browser cookies: Linux CDP clear all failed")
			return 0, errors.New("could not clear cookies in local Chromium CDP")
		}
		return removed, nil
	}

	wanted := map[string]bool{}
	for _, s := range sites {
		wanted[s] = true
		if reg := siteOf(s); reg != "" {
			wanted[reg] = true
		}
	}
	matchesSite := func(domain string) bool {
		d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
		if d == "" {
			return false
		}
		if wanted[d] || wanted[siteOf(d)] {
			return true
		}
		for _, s := range sites {
			if d == s || strings.HasSuffix(d, "."+s) {
				return true
			}
		}
		return false
	}

	var toDelete []cdpFullCookie
	for _, c := range before {
		if matchesSite(c.Domain) {
			toDelete = append(toDelete, c)
		}
	}
	if len(toDelete) == 0 {
		return 0, nil
	}
	removed := 0
	err = withEphemeralCDPTab(ctx, client, func(tabSID string) error {
		for _, c := range toDelete {
			path := c.Path
			if path == "" {
				path = "/"
			}
			if delErr := client.call(ctx, tabSID, "Network.deleteCookies", map[string]any{
				"name":   c.Name,
				"domain": c.Domain,
				"path":   path,
			}, nil); delErr != nil {
				return delErr
			}
			removed++
		}
		return nil
	})
	if err != nil {
		cookieLog("browser cookies: Linux CDP clear sites failed")
		return 0, errors.New("could not clear site cookies in local Chromium CDP")
	}
	return removed, nil
}

// cdpBrowserCookies answers browser.cookies.list / .import / .clear on Linux CDP nodes.
func cdpBrowserCookies(ctx context.Context, method string, params json.RawMessage) (*proto.BrowserCookies, error) {
	var p struct {
		Cookies []proto.BrowserCookie `json:"cookies"`
		Sites   []string              `json:"sites"`
		All     bool                  `json:"all"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}

	switch method {
	case "browser.cookies.list":
		client, _, err := cdpConnect(ctx)
		if err != nil {
			return nil, err
		}
		defer client.close()
		all, err := cdpGetAllCookies(ctx, client)
		if err != nil {
			return nil, err
		}
		return &proto.BrowserCookies{Sites: sitesOf(rawCookiesOf(all))}, nil

	case "browser.cookies.import":
		if len(p.Cookies) == 0 {
			return nil, errors.New("no cookies to import")
		}
		if len(p.Cookies) > maxImport {
			return nil, fmt.Errorf("at most %d cookies may be imported at once", maxImport)
		}
		cdpList, skipped := toCDP(p.Cookies, time.Now())
		if len(cdpList) == 0 {
			return nil, errors.New("no valid cookies to import: all were expired or malformed")
		}
		client, _, err := cdpConnect(ctx)
		if err != nil {
			return nil, err
		}
		defer client.close()
		if err := cdpSetCookies(ctx, client, cdpList); err != nil {
			return nil, err
		}
		all, err := cdpGetAllCookies(ctx, client)
		if err != nil {
			return nil, err
		}
		return &proto.BrowserCookies{
			Sites:    sitesOf(rawCookiesOf(all)),
			Imported: len(cdpList),
			Skipped:  skipped,
		}, nil

	case "browser.cookies.clear":
		sites := make([]string, 0, len(p.Sites))
		for _, s := range p.Sites {
			s = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), ".")
			if s != "" && !strings.ContainsAny(s, "/ :\t\r\n") && !slices.Contains(sites, s) {
				sites = append(sites, s)
			}
		}
		if !p.All && len(sites) == 0 {
			return nil, errors.New("specify sites to clear or set all=true")
		}
		client, _, err := cdpConnect(ctx)
		if err != nil {
			return nil, err
		}
		defer client.close()
		removed, err := cdpClearCookies(ctx, client, sites, p.All)
		if err != nil {
			return nil, err
		}
		all, err := cdpGetAllCookies(ctx, client)
		if err != nil {
			return nil, err
		}
		return &proto.BrowserCookies{
			Sites:   sitesOf(rawCookiesOf(all)),
			Removed: removed,
		}, nil

	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

func cdpBrowserCookiesExport(ctx context.Context, sites []string) (*proto.BrowserCookieExport, error) {
	client, _, err := cdpConnect(ctx)
	if err != nil {
		return nil, err
	}
	defer client.close()
	all, err := cdpGetAllCookies(ctx, client)
	if err != nil {
		return nil, err
	}
	return &proto.BrowserCookieExport{
		Cookies: filterExportCookies(all, sites, time.Now()),
	}, nil
}

// browserCookiesExport answers browser.cookies.export on both Linux CDP and macOS ego nodes.
// Refuses empty, malformed, wildcard, or public-suffix site lists to prevent accidental full-jar export.
func browserCookiesExport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookieExport, error) {
	var p struct {
		Sites []string `json:"sites"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	sites, err := validateExportSites(p.Sites)
	if err != nil {
		return nil, err
	}
	if browserOS == "linux" {
		return cdpBrowserCookiesExport(ctx, sites)
	}
	return egoBrowserCookiesExport(ctx, sites)
}
