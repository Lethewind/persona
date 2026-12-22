package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	// HeaderRole is the hub-injected caller role (wire.HeaderRole).
	HeaderRole = "X-Persona-Role"
	// HeaderDevice is the hub-injected device id the caller authenticated with.
	HeaderDevice = "X-Persona-Device"

	// masterDevice is the canonical device identity for calls made with the
	// hub's own master token (an empty X-Persona-Device).
	masterDevice = "master"

	// extensionID is the manifest id, used to build the hub route prefixes.
	extensionID = "model-relay"

	extensionPrefix = "/api/v1/extensions/" + extensionID
	pluginPrefix    = "/api/v1/plugins/" + extensionID
)

// route is one allowlisted upstream endpoint.
type route struct {
	method string
	path   string
	openAI bool // only served when enable_openai_routes is on
}

// anthropicRoutes are always available.
var anthropicRoutes = []route{
	{http.MethodPost, "/v1/messages", false},
	{http.MethodPost, "/v1/messages/count_tokens", false},
	{http.MethodGet, "/v1/models", false},
}

// openAIRoutes are opt-in.
var openAIRoutes = []route{
	{http.MethodPost, "/v1/chat/completions", true},
	{http.MethodPost, "/v1/responses", true},
}

// routeTable maps an allowlisted path to the methods it accepts, honoring the
// OpenAI switch.
func routeTable(openAI bool) map[string][]string {
	table := make(map[string][]string)
	for _, rt := range anthropicRoutes {
		table[rt.path] = append(table[rt.path], rt.method)
	}
	if openAI {
		for _, rt := range openAIRoutes {
			table[rt.path] = append(table[rt.path], rt.method)
		}
	}
	return table
}

// droppedRequestHeaders are inbound headers that must never reach the
// upstream: caller credentials, cookies, proxy forwarding metadata and every
// hub-injected Persona identity header.
var droppedRequestHeaders = map[string]struct{}{
	"Authorization":       {},
	"X-Api-Key":           {},
	"Cookie":              {},
	"Proxy-Authorization": {},
	"Forwarded":           {},
}

// isDroppedHeader reports whether a canonical header name is stripped.
func isDroppedHeader(name string) bool {
	if _, ok := droppedRequestHeaders[name]; ok {
		return true
	}
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "x-forwarded-") {
		return true
	}
	if strings.HasPrefix(lower, "x-persona-") {
		return true
	}
	return false
}

// relay is the HTTP front door: access control, path allowlist and the
// streaming reverse proxy.
type relay struct {
	current func() *snapshot
	counts  *counters
	hubURL  string

	// upstreamTransport is overridable in tests; nil builds the default.
	upstreamTransport http.RoundTripper
}

func newRelay(current func() *snapshot, counts *counters, hubURL string) *relay {
	return &relay{current: current, counts: counts, hubURL: hubURL}
}

// ServeHTTP implements http.Handler.
func (rl *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rl.counts.requestsTotal.Add(1)

	escaped := r.URL.EscapedPath()
	if bad := validatePathEncoding(escaped); bad != "" {
		rl.deny(w, http.StatusBadRequest, bad)
		return
	}
	rest, hadPrefix := stripRelayPrefix(escaped)
	if !hadPrefix && !strings.HasPrefix(rest, "/v1/") {
		// The hub normally strips the extension prefix before forwarding to
		// the socket; anything else is outside the relay's route surface.
		rl.deny(w, http.StatusNotFound, "not found")
		return
	}

	// Authentication comes before configuration state and routing: an
	// unauthenticated caller must not learn whether the relay is configured.
	if !rl.checkRole(w, r) {
		return
	}

	snap := rl.current()
	if snap == nil {
		writeRelayError(w, http.StatusServiceUnavailable, "configuration_error", "relay is starting")
		return
	}

	// The device allowlist is enforced before readiness so a denied device is
	// rejected even while the upstream settings are incomplete.
	if !rl.checkDevice(w, r, snap) {
		return
	}

	if !snap.ready {
		reason := "relay is not configured"
		if snap.reason != "" {
			reason = snap.reason
		}
		writeRelayError(w, http.StatusServiceUnavailable, "configuration_error", reason)
		return
	}

	table := routeTable(snap.cfg.EnableOpenAIRoutes)
	methods, pathKnown := table[rest]
	if !pathKnown {
		rl.deny(w, http.StatusNotFound, "not found")
		return
	}
	if !containsMethod(methods, r.Method) {
		w.Header().Set("Allow", strings.Join(methods, ", "))
		rl.deny(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if rest == "/v1/models" && r.Method == http.MethodGet && !emptyBody(r) {
		rl.deny(w, http.StatusBadRequest, "GET /v1/models must not carry a request body")
		return
	}

	rl.proxy(w, r, snap, rest)
}

// deny records a rejected request and writes a JSON error.
func (rl *relay) deny(w http.ResponseWriter, status int, message string) {
	rl.counts.requestsDenied.Add(1)
	writeRelayError(w, status, http.StatusText(status), message)
}

// checkRole enforces exactly one full-role caller. It writes the response
// and returns false when the request must stop.
func (rl *relay) checkRole(w http.ResponseWriter, r *http.Request) bool {
	roles := r.Header.Values(HeaderRole)
	// Exact single-value match: the hub sends one canonical role header;
	// multi-value or whitespace variants fail closed.
	if len(roles) != 1 || roles[0] != "full" {
		rl.deny(w, http.StatusForbidden, "full-role device token required")
		return false
	}
	return true
}

// checkDevice enforces the optional device allowlist. An empty device id is
// canonicalized to master, which is allowed only when explicitly listed.
func (rl *relay) checkDevice(w http.ResponseWriter, r *http.Request, snap *snapshot) bool {
	if len(snap.devices) == 0 {
		return true
	}
	device := strings.TrimSpace(r.Header.Get(HeaderDevice))
	if device == "" {
		device = masterDevice
	}
	if _, ok := snap.devices[device]; !ok {
		rl.deny(w, http.StatusForbidden, "device is not allowed to use the relay")
		return false
	}
	return true
}

// validatePathEncoding rejects traversal segments and encoded slashes that
// could smuggle a different path past the allowlist. It returns a public
// reason, or "" when the path is clean.
func validatePathEncoding(escaped string) string {
	lower := strings.ToLower(escaped)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return "encoded path separators are not allowed"
	}
	if strings.Contains(escaped, "\\") {
		return "backslash paths are not allowed"
	}
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return "invalid URL encoding"
	}
	for segment := range strings.SplitSeq(decoded, "/") {
		if segment == ".." {
			return "path traversal is not allowed"
		}
	}
	return ""
}

// stripRelayPrefix removes an exact extension/plugin prefix. The second
// return reports whether a known prefix was present; when false, the first
// return is the unchanged path for bare-path handling.
func stripRelayPrefix(escaped string) (string, bool) {
	for _, prefix := range []string{extensionPrefix, pluginPrefix} {
		if escaped == prefix {
			return "/", true
		}
		if strings.HasPrefix(escaped, prefix+"/") {
			return escaped[len(prefix):], true
		}
	}
	return escaped, false
}

func containsMethod(methods []string, method string) bool {
	return slices.Contains(methods, method)
}

// emptyBody reports whether a request carries no body. A positive
// Content-Length is decisive; a zero length or absent body is empty. An
// unknown length (chunked) is probed for one byte: any readable byte marks a
// body, and the request is rejected before the proxy runs.
func emptyBody(r *http.Request) bool {
	if r.ContentLength > 0 {
		return false
	}
	if r.ContentLength == 0 || r.Body == nil {
		return true
	}
	var buf [1]byte
	if _, err := io.ReadFull(r.Body, buf[:]); err == nil {
		return false
	}
	return true
}

// joinUpstreamPath maps an allowlisted API path onto the configured base URL
// without duplicating a trailing /v1 segment.
func joinUpstreamPath(base *url.URL, apiPath string) *url.URL {
	basePath := strings.TrimRight(base.Path, "/")
	suffix := apiPath
	if basePath == "/v1" || strings.HasSuffix(basePath, "/v1") {
		// The base already names the API version root; apiPath starts with /v1/.
		suffix = strings.TrimPrefix(apiPath, "/v1")
	}
	target := *base
	if basePath == "" {
		target.Path = apiPath
	} else {
		target.Path = basePath + suffix
	}
	target.RawPath = "" // let url.URL re-encode the clean path
	return &target
}

// proxy builds the ReverseProxy bound to the validated snapshot.
func (rl *relay) proxy(w http.ResponseWriter, r *http.Request, snap *snapshot, apiPath string) {
	target := joinUpstreamPath(snap.base, apiPath)

	timeout := time.Duration(snap.cfg.UpstreamTimeoutSeconds) * time.Second
	transport := rl.upstreamTransport
	if transport == nil {
		transport = &upstreamRoundTripper{
			snap: snap,
			base: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				ResponseHeaderTimeout: timeout,
				DisableCompression:    true,
			},
		}
	}

	proxy := &httputil.ReverseProxy{
		FlushInterval: -1, // flush each SSE chunk immediately
		Transport:     transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			out.URL.Path = target.Path
			out.URL.RawPath = target.RawPath
			out.URL.RawQuery = r.URL.RawQuery
			out.Host = target.Host
			// Header sanitization and credential injection happen in the
			// RoundTripper, the final boundary before bytes leave the process.
		},
		ModifyResponse: func(resp *http.Response) error {
			// Never pass cookies or redirect locations back to the client.
			resp.Header.Del("Set-Cookie")
			resp.Header.Del("Location")
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				rl.counts.requestsUpstreamErr.Add(1)
				body := `{"error":{"type":"bad_gateway","message":"upstream redirects are not followed"}}`
				_ = resp.Body.Close() // replace it below; the proxy would otherwise drain the old body
				resp.StatusCode = http.StatusBadGateway
				resp.Status = "502 Bad Gateway"
				resp.Header.Set("Content-Type", "application/json")
				resp.Header.Set("Content-Length", itoa(len(body)))
				resp.Header.Del("Content-Encoding")
				resp.ContentLength = int64(len(body))
				resp.Body = io.NopCloser(strings.NewReader(body))
			} else if resp.StatusCode >= 500 {
				rl.counts.requestsUpstreamErr.Add(1)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			rl.counts.requestsUpstreamErr.Add(1)
			writeRelayError(w, http.StatusBadGateway, "bad_gateway", "upstream request failed")
		},
	}

	// True full-duplex streaming so SSE chunks reach the client as produced.
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.EnableFullDuplex()
	}

	proxy.ServeHTTP(w, r)
}

// filterRequestHeaders removes every inbound header that must not reach the
// upstream while leaving the safe protocol headers intact.
func filterRequestHeaders(h http.Header) {
	for name := range h {
		if isDroppedHeader(name) {
			h.Del(name)
		}
	}
	// Hop-by-hop headers are normally managed by ReverseProxy, but remove the
	// ones the policy calls out explicitly plus connection-listed tokens.
	for _, name := range []string{"Proxy-Connection", "Keep-Alive", "Te", "Trailer", "Upgrade"} {
		h.Del(name)
	}
	if conn := h.Values("Connection"); len(conn) > 0 {
		for token := range strings.SplitSeq(strings.Join(conn, ","), ",") {
			h.Del(strings.TrimSpace(token))
		}
		h.Del("Connection")
	}
}

// injectAuth sets exactly one upstream credential header per auth mode.
func injectAuth(h http.Header, snap *snapshot) {
	switch snap.cfg.AuthMode {
	case "bearer":
		h.Set("Authorization", "Bearer "+snap.apiKey)
	default:
		h.Set("X-Api-Key", snap.apiKey)
	}
}

// upstreamRoundTripper is the single header boundary: it strips every inbound
// credential and forwarding header, injects the sealed upstream credential,
// and removes any X-Forwarded-* metadata ReverseProxy may append. Doing this
// here (rather than in Rewrite) guarantees the injected key is never removed
// by a second filtering pass and that no forbidden header reaches the wire.
type upstreamRoundTripper struct {
	snap *snapshot
	base http.RoundTripper
}

func (rt *upstreamRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	filterRequestHeaders(req.Header)
	injectAuth(req.Header, rt.snap)
	// Identity encoding keeps upstream bytes untouched and stops the transport
	// from requesting gzip that would buffer an SSE stream.
	req.Header.Set("Accept-Encoding", "identity")
	for name := range req.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-forwarded-") {
			req.Header.Del(name)
		}
	}
	if rt.base != nil {
		return rt.base.RoundTrip(req)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// writeRelayError writes a stable JSON error body. It never includes the
// upstream URL, key or any request detail.
func writeRelayError(w http.ResponseWriter, status int, errType, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"type":    errType,
			"message": message,
		},
	})
}

// itoa avoids pulling strconv into the hot path for one length conversion.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
