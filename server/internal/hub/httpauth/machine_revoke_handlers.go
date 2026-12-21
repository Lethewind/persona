package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MachineRevokeDeps configures the compromised-node revocation HTTP handlers.
// Exported alias over unexported struct keeps the application layer at zero app-exported-record.
type MachineRevokeDeps = machineRevokeDeps

type machineRevokeDeps struct {
	Revoke   func(ctx context.Context, id wireids.MachineID, reason, actor, via string) (machineremove.RevokeResult, error)
	Unrevoke func(ctx context.Context, id wireids.MachineID, actor, via string) (machineremove.UnrevokeResult, error)
	List     func(ctx context.Context) ([]machineremove.RevocationRecord, error)
}

// MachineRevokeRequest is the optional JSON body accepted by POST .../revoke.
type MachineRevokeRequest = machineRevokeRequest

type machineRevokeRequest struct {
	Reason string `json:"reason,omitempty"`
}

// MachineRevokeResponse is returned by POST .../machines/{id}/revoke and POST .../nodes/{id}/revoke.
type MachineRevokeResponse = machineRevokeResponse

type machineRevokeResponse struct {
	OK                 bool                           `json:"ok"`
	Revocation         machineremove.RevocationRecord `json:"revocation"`
	CredentialsRevoked int                            `json:"credentials_revoked"`
	ConnectorRevoked   bool                           `json:"connector_revoked"`
	AlreadyRevoked     bool                           `json:"already_revoked,omitempty"`
	MembersNotified    []wireids.HubID                `json:"members_notified,omitempty"`
	MembersDeferred    []wireids.HubID                `json:"members_deferred,omitempty"`
}

// MachineUnrevokeResponse is returned by POST .../machines/{id}/unrevoke and POST .../nodes/{id}/unrevoke.
type MachineUnrevokeResponse = machineUnrevokeResponse

type machineUnrevokeResponse struct {
	OK              bool              `json:"ok"`
	MachineID       wireids.MachineID `json:"machine_id"`
	Unrevoked       bool              `json:"unrevoked"`
	RePairRequired  bool              `json:"re_pair_required"`
	MembersNotified []wireids.HubID   `json:"members_notified,omitempty"`
	MembersDeferred []wireids.HubID   `json:"members_deferred,omitempty"`
}

// MachineRevokedListResponse is returned by GET .../machines/revoked and GET .../nodes/revoked.
type MachineRevokedListResponse = machineRevokedListResponse

type machineRevokedListResponse struct {
	Revoked []machineremove.RevocationRecord `json:"revoked"`
}

func decodeOptionalStrictJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON data")
		}
		return err
	}
	return nil
}

func clipRevokeReason(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func validRevokeMachineID(raw string) (wireids.MachineID, error) {
	if raw == "" {
		return "", errors.New("machine id is required")
	}
	if len(raw) > 128 {
		return "", errors.New("machine id exceeds 128 bytes")
	}
	if !utf8.ValidString(raw) {
		return "", errors.New("machine id must be valid UTF-8")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", errors.New("machine id must not contain whitespace or control characters")
		}
	}
	return wireids.MachineID(raw), nil
}

// ServeMachineRevoke serves POST /api/v1/admin/machines/{id}/revoke, POST /api/v1/admin/cli/nodes/{id}/revoke,
// and POST /api/v1/machines/{id}/revoke.
func ServeMachineRevoke(w http.ResponseWriter, r *http.Request, d MachineRevokeDeps, actor, via string) {
	id, err := validRevokeMachineID(r.PathValue("id"))
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}
	var req machineRevokeRequest
	if err := decodeOptionalStrictJSON(w, r, &req, 16<<10); err != nil {
		writeDRBodyError(w, err)
		return
	}
	if d.Revoke == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("revocation service unavailable"))
		return
	}
	res, err := d.Revoke(r.Context(), id, clipRevokeReason(req.Reason, 500), actor, via)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, machineRevokeResponse{
		OK:                 true,
		Revocation:         res.Record,
		CredentialsRevoked: res.CredentialsRevoked,
		ConnectorRevoked:   res.ConnectorRevoked,
		AlreadyRevoked:     res.AlreadyRevoked,
		MembersNotified:    res.MembersNotified,
		MembersDeferred:    res.MembersDeferred,
	})
}

// ServeMachineUnrevoke serves POST /api/v1/admin/machines/{id}/unrevoke and POST /api/v1/admin/cli/nodes/{id}/unrevoke.
func ServeMachineUnrevoke(w http.ResponseWriter, r *http.Request, d MachineRevokeDeps, actor, via string) {
	id, err := validRevokeMachineID(r.PathValue("id"))
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}
	var empty struct{}
	if err := decodeOptionalStrictJSON(w, r, &empty, 4<<10); err != nil {
		writeDRBodyError(w, err)
		return
	}
	if d.Unrevoke == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("revocation service unavailable"))
		return
	}
	res, err := d.Unrevoke(r.Context(), id, actor, via)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, machineUnrevokeResponse{
		OK:              true,
		MachineID:       res.MachineID,
		Unrevoked:       res.Unrevoked,
		RePairRequired:  res.RePairRequired,
		MembersNotified: res.MembersNotified,
		MembersDeferred: res.MembersDeferred,
	})
}

// ServeMachineRevokedList serves GET /api/v1/admin/machines/revoked and GET /api/v1/admin/cli/nodes/revoked.
func ServeMachineRevokedList(w http.ResponseWriter, r *http.Request, d MachineRevokeDeps) {
	if d.List == nil {
		writeJSON(w, machineRevokedListResponse{Revoked: []machineremove.RevocationRecord{}})
		return
	}
	list, err := d.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []machineremove.RevocationRecord{}
	}
	writeJSON(w, machineRevokedListResponse{Revoked: list})
}

// ---- Pure helpers sunk from internal/hub root to keep hub/ shrinking ----

// AdminPage serves web/admin/ from dir on disk or embedded fallback with strict security headers.
func AdminPage(dir string, embedded fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var site fs.FS
		if st, err := os.Stat(filepath.Join(dir, "admin", "index.html")); err == nil && !st.IsDir() {
			site = os.DirFS(dir)
		} else if embedded != nil {
			if st, err := fs.Stat(embedded, "admin/index.html"); err == nil && !st.IsDir() {
				site = embedded
			}
		}
		if site == nil {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		file := name
		if st, err := fs.Stat(site, name); err != nil || st.IsDir() || strings.HasPrefix(path.Base(name), ".") {
			if strings.HasPrefix(name, "admin/assets/") {
				http.NotFound(w, r)
				return
			}
			file = "admin/index.html"
		}
		if file == "admin/index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		} else if strings.HasPrefix(file, "admin/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		f, err := site.Open(file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		rs, ok := f.(io.ReadSeeker)
		if err != nil || !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, path.Base(file), st.ModTime(), rs)
	})
}

// RemoveMachineEntry takes the machine entry out of hub.json; found is false when it was not there.
func RemoveMachineEntry(dir, id string) (bool, error) {
	found := false
	err := EditHubJSON(dir, func(o *JSONObject) error {
		list, err := MachineEntries(o)
		if err != nil {
			return err
		}
		kept := make([]json.RawMessage, 0, len(list))
		for _, raw := range list {
			if MachineEntryID(raw) == id {
				found = true
				continue
			}
			kept = append(kept, raw)
		}
		if !found {
			return nil
		}
		return o.Set("machines", kept)
	})
	return found, err
}

// ForwardedHTTPS reports whether a reverse proxy indicated the client spoke HTTPS to it.
func ForwardedHTTPS(r *http.Request) bool {
	if v := r.Header.Get("X-Forwarded-Proto"); v != "" {
		first, _, _ := strings.Cut(v, ",")
		return strings.EqualFold(strings.TrimSpace(first), "https")
	}
	for _, v := range r.Header.Values("Forwarded") {
		element, _, _ := strings.Cut(v, ",")
		for _, pair := range strings.Split(element, ";") {
			k, val, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "proto") {
				return strings.EqualFold(strings.Trim(strings.TrimSpace(val), `"`), "https")
			}
		}
	}
	return false
}

// WebSignInBase validates the page URL for browser sign-in pairing links.
func WebSignInBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" || u.User != nil {
		return "", errors.New("web must be the page's http(s) address, without a #fragment")
	}
	return raw, nil
}

// LocalPairMDNSHost resolves the macOS Bonjour LocalHostName for LAN pairing candidates.
func LocalPairMDNSHost(ctx context.Context, validLabel func(string) bool) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", "LocalHostName").Output()
	name := strings.ToLower(strings.TrimSpace(string(out)))
	if err != nil || (validLabel != nil && !validLabel(name)) || name == "localhost" {
		return ""
	}
	return name + ".local"
}

// BuildPairURL encodes a persona://pair or persona://link URL from its structured fields.
func BuildPairURL(rawURL, token, machine, hubID, fp, fpNext string, tlsPort int, alt, via, viaFP, viaFPNext []string) string {
	values := url.Values{"url": {rawURL}, "token": {token}}
	if machine != "" {
		values.Set("machine", machine)
	}
	if hubID != "" {
		values.Set("hub", hubID)
	}
	if fp != "" {
		values.Set("fp", fp)
		if fpNext != "" && fpNext != fp {
			values.Set("fp_next", fpNext)
		}
	}
	if tlsPort > 0 {
		values.Set("tls", strconv.Itoa(tlsPort))
	}
	for _, a := range alt {
		values.Add("alt", a)
	}
	AppendPairViaQuery(values, via, viaFP, viaFPNext, machine != "")
	if machine != "" {
		return "persona://link?" + values.Encode()
	}
	return "persona://pair?" + values.Encode()
}

// SelectIPv6AppPairURL picks a single-subnet IPv6 LAN URL for local app pairing when applicable.
func SelectIPv6AppPairURL(publicURL, listen, host string, hostErr error, inContainer bool, walk func(func(kind, scheme, rawURL string) bool)) string {
	bind, port, err := net.SplitHostPort(listen)
	if err != nil || hostErr != nil || host == "" || strings.ContainsAny(host, ".:") || strings.EqualFold(host, "localhost") ||
		publicURL != "http://"+net.JoinHostPort(host, port) || inContainer {
		return publicURL
	}
	if bind != "" {
		addr, err := netip.ParseAddr(bind)
		if err != nil || !addr.Unmap().Is6() {
			return publicURL
		}
	}
	var candidate string
	var subnet netip.Prefix
	abort := false
	walk(func(kind, scheme, rawURL string) bool {
		if kind != "lan" || scheme != "http" {
			return true
		}
		u, err := url.Parse(rawURL)
		if err != nil || u.Port() != port {
			return true
		}
		addr, err := netip.ParseAddr(u.Hostname())
		if err != nil || !addr.Is6() {
			abort = true
			return false
		}
		prefix := netip.PrefixFrom(addr, 64).Masked()
		if candidate == "" {
			candidate, subnet = rawURL, prefix
		} else if prefix != subnet {
			abort = true
			return false
		}
		return true
	})
	if !abort && candidate != "" {
		return candidate
	}
	return publicURL
}

// SelectAppPairLAN picks at most one direct LAN or Bonjour alternative URL for app pairing codes.
func SelectAppPairLAN(listen, mdnsHost string, firstScheme string, firstPort int, seen map[string]bool, altKey func(string) string, walk func(func(scheme, rawURL string) bool)) string {
	if firstScheme == "http" && mdnsHost != "" {
		host, _, _ := net.SplitHostPort(listen)
		ip, _ := netip.ParseAddr(host)
		if host == "" || ip.IsUnspecified() {
			localURL := "http://" + net.JoinHostPort(mdnsHost, strconv.Itoa(firstPort))
			if key := altKey(localURL); key != "" && !seen[key] {
				return localURL
			}
		}
	}
	var chosen string
	walk(func(scheme, rawURL string) bool {
		if seen[rawURL] {
			return true
		}
		u, _ := url.Parse(rawURL)
		ip, _ := netip.ParseAddr(u.Hostname())
		if scheme == "https" || ip.Is4() {
			chosen = rawURL
			return false
		}
		return true
	})
	return chosen
}
