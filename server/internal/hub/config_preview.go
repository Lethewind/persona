package hub

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

// PreviewConfig configures isolated wildcard-subdomain origins for web dev-server previews
// (docs/web/preview.md "Isolated preview origin", docs/operations/config.md).
// Empty (the default) disables preview-origin proxying completely.
type PreviewConfig struct {
	// Domain is the wildcard base domain (e.g. "preview.example.com"), serving each
	// (machine, port) at https://<label>.<domain>. Empty disables the feature.
	Domain string `json:"domain,omitempty"`
	// Port is an optional external HTTPS port included in preview URLs (1..65535).
	// When omitted or 0, defaults to the hub's TLS listener port if cert_file is set, else 443.
	Port int `json:"port,omitempty"`
	// CertFile and KeyFile are an optional wildcard TLS certificate and private key for
	// *.<domain>, served by public.tls_listen on matching SNI and reloaded periodically.
	// Omit both when a reverse proxy in front of the hub terminates TLS.
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	// AllowedAncestors lists additional canonical http(s)://host[:port] web origins
	// permitted to embed preview iframes via Content-Security-Policy: frame-ancestors
	// alongside the hub's own web origins (public_url, public.advertise).
	AllowedAncestors []string `json:"allowed_ancestors,omitempty"`
}

// The Host/Origin/DNS canonicalizers below are the root compatibility forwarders for the
// shared config surfaces (public, sandbox, artifact and pairing validation). Their single
// implementation lives in the Hub-free previeworigin package; new preview code should call
// previeworigin directly. The preview-only HostLabel rule has no external caller and moved
// entirely to previeworigin.HostLabel.

func previewDomainOf(raw string) (string, error) {
	return previeworigin.DomainOf(raw)
}

func isValidDNSLabel(label string) bool {
	return previeworigin.ValidDNSLabel(label)
}

func previewRequestHost(rawHost string) string {
	return previeworigin.RequestHost(rawHost)
}

func hostMatchesPreviewDomain(host, domain string) bool {
	return previeworigin.MatchesDomain(host, domain)
}

func canonicalPreviewOrigin(raw string, allowPath bool) string {
	return previeworigin.CanonicalOrigin(raw, allowPath)
}

// checkPreview validates hub.json's preview section at startup.
func (c *Config) checkPreview() error {
	if c == nil {
		return nil
	}
	p := c.Preview
	hasOther := p.Port != 0 || p.CertFile != "" || p.KeyFile != "" || len(p.AllowedAncestors) > 0
	if strings.TrimSpace(p.Domain) == "" {
		if hasOther {
			return errors.New("preview.domain is required when other preview.* settings are configured")
		}
		return nil
	}
	domain, err := previewDomainOf(p.Domain)
	if err != nil {
		return err
	}
	if p.Port < 0 || p.Port > 65535 {
		return fmt.Errorf("preview.port %d: must be between 1 and 65535", p.Port)
	}
	if (p.CertFile == "") != (p.KeyFile == "") {
		return errors.New("preview.cert_file and preview.key_file must be set together")
	}
	if p.CertFile != "" && strings.TrimSpace(c.Public.TLSListen) == "" {
		return errors.New("preview.cert_file requires public.tls_listen")
	}
	if o := canonicalPreviewOrigin(c.PublicURL, true); o != "" {
		if u, err := url.Parse(o); err == nil && hostMatchesPreviewDomain(u.Hostname(), domain) {
			return fmt.Errorf("preview.domain %q must not overlap public_url %q", domain, c.PublicURL)
		}
	}
	for _, adv := range c.Public.Advertise {
		o := canonicalPreviewOrigin(adv, true)
		if o == "" && !strings.Contains(adv, "://") {
			o = canonicalPreviewOrigin("https://"+strings.TrimSpace(adv), true)
		}
		if o != "" {
			if u, err := url.Parse(o); err == nil && hostMatchesPreviewDomain(u.Hostname(), domain) {
				return fmt.Errorf("preview.domain %q must not overlap public.advertise %q", domain, adv)
			}
		}
	}
	if c.Sharing != nil && c.Sharing.PublicOrigin != "" {
		if o := canonicalPreviewOrigin(c.Sharing.PublicOrigin, false); o != "" {
			if u, err := url.Parse(o); err == nil && hostMatchesPreviewDomain(u.Hostname(), domain) {
				return fmt.Errorf("preview.domain %q must not overlap sharing.public_origin %q", domain, c.Sharing.PublicOrigin)
			}
		}
	}
	for _, anc := range p.AllowedAncestors {
		o := canonicalPreviewOrigin(anc, false)
		if o == "" {
			return fmt.Errorf("preview.allowed_ancestors: %q must be a canonical http:// or https:// origin", anc)
		}
		if u, err := url.Parse(o); err == nil && hostMatchesPreviewDomain(u.Hostname(), domain) {
			return fmt.Errorf("preview.allowed_ancestors: %q must not be under preview.domain %q", anc, domain)
		}
	}
	return nil
}
