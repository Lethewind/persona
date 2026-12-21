package httpauth

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
)

// Network page view and access/public edit handlers (exact root logic).

// NetworkField is one hub.json section edit; a nil value deletes the key.
type NetworkField = networkField

type networkField struct {
	Key   string
	Value any
}

func EditNetworkSection(o *JSONObject, section string, fields []NetworkField) error {
	return editNetworkSection(o, section, fields)
}

func editNetworkSection(o *JSONObject, section string, fields []NetworkField) error {
	if len(fields) == 0 {
		return nil
	}
	child, err := o.Object(section)
	if err != nil {
		return err
	}
	for _, f := range fields {
		if f.Value == nil {
			child.Del(f.Key)
		} else if err := child.Set(f.Key, f.Value); err != nil {
			return err
		}
	}
	o.SetObject(section, child)
	return nil
}

// NetworkView builds the GET /network body. It keeps the exact map key-set and value shapes.
func (a *Admin) NetworkView(r *http.Request) map[string]any {
	scope := a.scopeNow()
	file := a.d.File()
	disk, _ := a.d.Disk()
	public := a.d.Public()
	publicURL := a.d.PublicURL
	if disk != nil { // what the page edits: the file, which may be ahead of the running hub
		public = PublicView{
			TLSListen:     disk.Public.TLSListen,
			Advertise:     disk.Public.Advertise,
			AdvertiseIPv6: disk.Public.AdvertiseIPv6,
			AdvertiseLAN:  disk.Public.AdvertiseLAN,
		}
		publicURL = disk.PublicURL
	}
	var port int
	var fp, fpNext string
	if a.d.TLSPins != nil {
		port, fp, fpNext = a.d.TLSPins()
	} else if a.d.TLSPin != nil {
		port, fp = a.d.TLSPin()
	}
	if port <= 0 {
		port, fp, fpNext = 0, "", ""
	}
	tlsView := map[string]any{"listen": public.TLSListen, "port": port, "fp": fp}
	if fpNext != "" {
		tlsView["fp_next"] = fpNext
	}
	allowed := map[string]bool{}
	for _, access := range []string{AccessLoopback, AccessLAN, AccessCIDRs, AccessAny} {
		s := AdminScope{Access: access, CIDRs: scope.CIDRs, Trusted: scope.Trusted}
		allowed[access] = a.WouldAllow(r, s)
	}
	return map[string]any{
		"listen": a.d.Listen, "public_url": publicURL, "public_url_from_env": identity.Getenv("PERSONA_PUBLIC_URL") != "",
		"tls":            tlsView,
		"advertise":      NonNilSlice(public.Advertise),
		"advertise_ipv6": (public.AdvertiseIPv6 == nil && !a.security().PrivateNetworkOnly) || (public.AdvertiseIPv6 != nil && *public.AdvertiseIPv6),
		"advertise_lan":  public.AdvertiseLAN == nil || *public.AdvertiseLAN,
		"endpoints":      a.d.Endpoints(),
		"security": map[string]any{
			"trusted_cidrs": NonNilSlice(a.security().TrustedCIDRs), "allow_public_plaintext": a.security().AllowPublicPlaintext,
			"plaintext_loopback_only": a.security().PlaintextLoopbackOnly,
			"private_network_only":    a.security().PrivateNetworkOnly,
		},
		"admin": map[string]any{
			"access": scope.Access, "cidrs": CIDRStrings(scope.CIDRs), "session_hours": file.SessionLifetime(), "from_env": scope.FromEnv,
			"container": a.scope.isContainer(),
		},
		"you":     map[string]any{"address": a.remoteIP(r).String(), "tls": r.TLS != nil, "allowed": allowed},
		"restart": a.d.PendingRestart(a.d.RequestLang(r)),
	}
}

// HandleNetwork is GET /api/v1/admin/network.
func (a *Admin) HandleNetwork(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, a.NetworkView(r))
}

// HandleNetworkAccess is PUT /api/v1/admin/network/access.
func (a *Admin) HandleNetworkAccess(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Access string   `json:"access"`
		CIDRs  []string `json:"cidrs"`
		Force  bool     `json:"force"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	current := a.scopeNow()
	if current.FromEnv {
		writeErrCode(w, http.StatusConflict, "from_env",
			errors.New("the scope comes from PERSONA_ADMIN_ACCESS: change it where the hub is deployed"))
		return
	}
	cfg := AdminConfig{Access: strings.TrimSpace(in.Access)}
	if cfg.Access == AccessCIDRs {
		cfg.CIDRs = in.CIDRs
	}
	next, err := ScopeFrom(cfg)
	if err != nil || cfg.Access == "" {
		writeErrCode(w, http.StatusBadRequest, "invalid_access", errors.New("access: loopback, lan, cidrs or any"))
		return
	}
	if cfg.Access == AccessCIDRs {
		if len(next.CIDRs) == 0 {
			writeErrCode(w, http.StatusBadRequest, "invalid_cidr", errors.New("cidrs needs at least one network"))
			return
		}
		cfg.CIDRs = CIDRStrings(next.CIDRs)
	}
	next.Trusted = current.Trusted
	if !NarrowerAccess(current, next) {
		writeErrCode(w, http.StatusForbidden, "widen_cli_only",
			errors.New("the admin UI only narrows its scope: widen it on the hub's machine (personad hub admin access)"))
		return
	}
	if !in.Force && !a.WouldAllow(r, next) {
		writeErrCode(w, http.StatusConflict, "would_lock_you_out", errors.New("this browser would be outside the new scope"))
		return
	}
	fields := []NetworkField{{Key: "access", Value: cfg.Access}}
	if cfg.Access == AccessCIDRs {
		fields = append(fields, NetworkField{Key: "cidrs", Value: cfg.CIDRs})
	}
	err = EditHubJSON(a.d.Dir, func(o *JSONObject) error { return editNetworkSection(o, "admin", fields) })
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.d.ApplyFileAccess(cfg.Access, cfg.CIDRs)
	a.logf("admin: access narrowed to %s from the admin UI", cfg.Access)
	writeJSON(w, a.NetworkView(r))
}

// HandleNetworkPublic is PUT /api/v1/admin/network/public.
func (a *Admin) HandleNetworkPublic(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PublicURL *string   `json:"public_url"`
		TLSListen *string   `json:"tls_listen"`
		Advertise *[]string `json:"advertise"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	// The deployment owns PERSONA_PUBLIC_URL. Allow an unchanged value alongside other edits.
	if env := identity.Getenv("PERSONA_PUBLIC_URL"); env != "" && in.PublicURL != nil {
		if strings.TrimSpace(*in.PublicURL) != env {
			writeErrCode(w, http.StatusConflict, "from_env", errors.New("public_url comes from PERSONA_PUBLIC_URL: change it where the hub is deployed"))
			return
		}
		in.PublicURL = nil
	}
	if in.PublicURL != nil {
		v := strings.TrimSpace(*in.PublicURL)
		if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_public_url", i18n.Err("hub-admin_network.invalid_public_url"))
			return
		}
		*in.PublicURL = v
	}
	var fields []NetworkField
	if in.TLSListen != nil {
		v := strings.TrimSpace(*in.TLSListen)
		if v != "" {
			host, port, err := net.SplitHostPort(v)
			n, portErr := strconv.Atoi(port)
			_, hostErr := netip.ParseAddr(host)
			if err != nil || portErr != nil || n < 1 || n > 65535 || host != "" && hostErr != nil {
				writeErrCode(w, http.StatusBadRequest, "invalid_tls_listen", i18n.Err("hub-admin_network.invalid_tls_listen"))
				return
			}
			if _, current, err := net.SplitHostPort(a.d.Listen); err == nil && port == current {
				writeErrCode(w, http.StatusBadRequest, "invalid_tls_listen", i18n.Err("hub-admin_network.tls_listen_same_port"))
				return
			}
		}
		field := NetworkField{Key: "tls_listen"}
		if v != "" {
			field.Value = v
		}
		fields = append(fields, field)
	}
	if in.Advertise != nil {
		var advertise []string
		for _, ad := range *in.Advertise {
			if ad = strings.TrimSpace(ad); ad == "" {
				continue
			}
			if strings.ContainsAny(ad, " \t\n") || len(ad) > 300 {
				writeErrCode(w, http.StatusBadRequest, "invalid_advertise", i18n.Err("hub-admin_network.invalid_advertise"))
				return
			}
			advertise = append(advertise, ad)
		}
		field := NetworkField{Key: "advertise"}
		if len(advertise) != 0 {
			field.Value = advertise
		}
		fields = append(fields, field)
	}
	err := EditHubJSON(a.d.Dir, func(o *JSONObject) error {
		if in.PublicURL != nil {
			if err := o.Set("public_url", *in.PublicURL); err != nil {
				return err
			}
		}
		return editNetworkSection(o, "public", fields)
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.logf("admin: network settings written to hub.json (used after a restart)")
	writeJSON(w, a.NetworkView(r))
}

const machineNetworkTimeout = 15 * time.Second
