package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Standby member voice fallback (Refs #21994):
//
// When a client connects directly to a mesh member hub in standby (h.isMember() == true), voice traffic still
// prefers the primary (center) hub first. If forwarding to the primary fails (primary unreachable, dial or header
// timeout, or the primary returns voice unavailable such as 404/502/503/504), the member falls back to its own local
// voice extension instead of leaving the user without voice.
//
// Security boundaries kept intact:
//   - Auth rejections (401/403/429) and client errors (400) from the primary never trigger fallback.
//   - Local fallback always requires an authenticated roleFull principal: either validated locally by this member's
//     store/token, just verified by the primary over the authenticated mesh link (hdrPeerAuth), or cached in memory
//     from an earlier primary verification for the same (center, term) and immediately evicted on revocation.
//   - An unrecognized token during a primary outage never produces a false 401 (which apps treat as revocation): it
//     preserves the primary outage's 503 center_unreachable.
//   - Only extensions that are running locally with kind == "voice" are served by local fallback.

const (
	// hdrPeerAuth carries the primary hub's auth verdict back to the forwarding member over the authenticated mesh
	// link so the member can serve local voice fallback for primary-issued device tokens without writing them to its
	// own store. Stripped unconditionally before any response reaches a client.
	hdrPeerAuth = "X-Persona-Peer-Auth"
	// peerAuthRefused is hdrPeerAuth's other verdict: the primary's auth layer checked the credential the request
	// presented and refused it (authFailure). It is the only center 401 a member counts against the source
	// (memberForward): a center that did not see a credential (one sent in a form it cannot read, a version older than
	// the member) or a 401 from further on says nothing. Older members strip it as they strip every verdict, and it
	// never decodes as a principal (decodePeerAuth).
	peerAuthRefused = "refused"
	// hdrPeerLocal marks a request originated on a member hub's loopback with that member's master token (for example
	// the member's local voice subprocess querying sessions/machines while the primary is online but its voice is
	// unavailable). Stripped unconditionally from client requests and trusted only from a paired member of this group.
	hdrPeerLocal = "X-Persona-Peer-Local"

	voiceSpeakBodyLimit    = 64 << 10 // matches modules/voice/speak.go's 64 KiB JSON request limit
	voiceFallbackBodyLimit = 64 << 10 // bounded capture of center error / /info JSON bodies
	peerAuthCacheLimit     = 256
)

// Timeouts for primary-first voice forwarding before falling back to local voice (variables so tests can shorten them).
// Dial timeout bounds stream open on dead/black-holed links; header timeout bounds waiting for HTTP response headers
// and never interrupts an established /ws connection or a streaming /speak body after 200/101 headers arrive.
var (
	voiceForwardDialTimeout   = 5 * time.Second
	voiceForwardHeaderTimeout = 8 * time.Second
	voiceSpeakHeaderTimeout   = 20 * time.Second
)

// forwardedLocalKey marks a peer-forwarded request that originated on a member hub's own loopback with its master token.
type forwardedLocalKey struct{}

func forwardedLocal(r *http.Request) bool {
	ok, _ := r.Context().Value(forwardedLocalKey{}).(bool)
	return ok
}

// peerAuthVerdict records the principal authenticated by the primary hub's auth middleware on a peer-forwarded
// request, or that it refused the credential the request presented.
type peerAuthVerdict struct {
	mu      sync.Mutex
	set     bool
	p       principal
	refused bool
}

type peerAuthVerdictKey struct{}

func notePeerAuth(ctx context.Context, p principal) {
	v, ok := ctx.Value(peerAuthVerdictKey{}).(*peerAuthVerdict)
	if !ok || v == nil {
		return
	}
	v.mu.Lock()
	v.set = true
	v.p = p
	v.mu.Unlock()
}

// notePeerAuthRefused records that the auth layer refused the credential a peer-forwarded request presented.
func notePeerAuthRefused(ctx context.Context) {
	v, ok := ctx.Value(peerAuthVerdictKey{}).(*peerAuthVerdict)
	if !ok || v == nil {
		return
	}
	v.mu.Lock()
	v.refused = true
	v.mu.Unlock()
}

type wirePeerAuth struct {
	Signed *signedClient `json:"signed,omitempty"`
	Role   string        `json:"r"`
	ID     string        `json:"id,omitempty"`
	Name   string        `json:"n,omitempty"`
	Reg    bool          `json:"reg,omitempty"`
	Exp    int64         `json:"exp,omitempty"`
	Pair   bool          `json:"p,omitempty"`
}

func encodePeerAuth(p principal) string {
	w := wirePeerAuth{
		Signed: p.signed,
		Role:   p.Role,
		ID:     p.ID,
		Name:   p.Name,
		Reg:    p.registeredDevice,
		Pair:   p.PairHash != "",
	}
	if !p.ExpiresAt.IsZero() {
		w.Exp = p.ExpiresAt.UnixNano()
	}
	b, err := json.Marshal(w)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodePeerAuth(raw string) (principal, bool) {
	if raw == "" {
		return principal{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return principal{}, false
	}
	var w wirePeerAuth
	if json.Unmarshal(b, &w) != nil || w.Role == "" {
		return principal{}, false
	}
	p := principal{
		signed:           w.Signed,
		ID:               w.ID,
		Name:             w.Name,
		Role:             w.Role,
		registeredDevice: w.Reg,
	}
	if w.Exp > 0 {
		p.ExpiresAt = time.Unix(0, w.Exp)
	}
	if w.Pair {
		p.PairHash = "peer"
	}
	return p, true
}

// peerAuthWriter wraps a servePeerHTTP ResponseWriter on the primary hub so hdrPeerAuth is emitted if and only if
// the hub's own auth middleware verified the request (stripping any value written by downstream handlers/extensions).
type peerAuthWriter struct {
	http.ResponseWriter
	verdict *peerAuthVerdict
	sent    bool
}

func (w *peerAuthWriter) stamp(final bool) {
	if w.sent {
		return
	}
	w.ResponseWriter.Header().Del(hdrPeerAuth)
	if w.verdict != nil {
		w.verdict.mu.Lock()
		set, p, refused := w.verdict.set, w.verdict.p, w.verdict.refused
		w.verdict.mu.Unlock()
		if refused { // even after the auth layer took it: a pairing code traded already is refused by its handler
			w.ResponseWriter.Header().Set(hdrPeerAuth, peerAuthRefused)
		} else if set {
			if enc := encodePeerAuth(p); enc != "" {
				w.ResponseWriter.Header().Set(hdrPeerAuth, enc)
			}
		}
	}
	w.sent = final
}

func (w *peerAuthWriter) WriteHeader(code int) {
	w.stamp(code >= 200 || code == http.StatusSwitchingProtocols)
	w.ResponseWriter.WriteHeader(code)
}

func (w *peerAuthWriter) Write(b []byte) (int, error) {
	w.stamp(true)
	return w.ResponseWriter.Write(b)
}

func (w *peerAuthWriter) Flush() {
	w.stamp(true)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *peerAuthWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type cachedPeerAuth struct {
	center string
	term   int64
	p      principal
	at     time.Time
}

// cachePeerAuth remembers a primary-verified full device credential in memory on a member hub for the current
// (center, term), so direct voice fallback continues working if the primary later becomes unreachable.
func (h *Hub) cachePeerAuth(tok string, p principal) {
	if tok == "" || p.signed != nil || !p.registeredDevice || p.Role != roleFull || p.ID == "" || !p.ExpiresAt.IsZero() {
		return
	}
	if h.isDeviceRevoked(p.ID) {
		return
	}
	hash := hashToken(tok)
	g := h.group()
	if g.Center == "" || g.Center == h.hubID() {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.peerAuthRevoked != nil {
		if _, gone := ms.peerAuthRevoked[p.ID]; gone {
			return
		}
		if _, gone := ms.peerAuthRevoked[hash]; gone {
			return
		}
	}
	if ms.peerAuth == nil {
		ms.peerAuth = map[string]cachedPeerAuth{}
	}
	if len(ms.peerAuth) >= peerAuthCacheLimit {
		oldestKey := ""
		var oldest time.Time
		for k, v := range ms.peerAuth {
			if oldestKey == "" || v.at.Before(oldest) {
				oldestKey, oldest = k, v.at
			}
		}
		if oldestKey != "" {
			delete(ms.peerAuth, oldestKey)
		}
	}
	ms.peerAuth[hash] = cachedPeerAuth{center: g.Center, term: g.Term, p: p, at: time.Now()}
}

func (h *Hub) lookupPeerAuth(tok string) (principal, bool) {
	if tok == "" {
		return principal{}, false
	}
	hash := hashToken(tok)
	g := h.group()
	ms := &h.mesh
	ms.mu.Lock()
	entry, ok := ms.peerAuth[hash]
	if ok && ms.peerAuthRevoked != nil {
		if _, gone := ms.peerAuthRevoked[hash]; gone {
			ok = false
		} else if _, gone := ms.peerAuthRevoked[entry.p.ID]; gone {
			ok = false
		}
	}
	ms.mu.Unlock()
	if !ok || entry.center != g.Center || entry.term != g.Term {
		return principal{}, false
	}
	if h.isDeviceRevoked(entry.p.ID) {
		return principal{}, false
	}
	return entry.p, true
}

func (h *Hub) forgetPeerAuthDevice(id string) {
	if id == "" {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.peerAuthRevoked == nil {
		ms.peerAuthRevoked = map[string]struct{}{}
	}
	ms.peerAuthRevoked[id] = struct{}{}
	for k, v := range ms.peerAuth {
		if v.p.ID == id {
			delete(ms.peerAuth, k)
		}
	}
}

func (h *Hub) revokePeerAuth(list []db.ExportedToken) {
	if len(list) == 0 {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.peerAuthRevoked == nil {
		ms.peerAuthRevoked = map[string]struct{}{}
	}
	for _, t := range list {
		if t.ID != "" {
			ms.peerAuthRevoked[t.ID] = struct{}{}
		}
		if t.Hash != "" {
			ms.peerAuthRevoked[t.Hash] = struct{}{}
			delete(ms.peerAuth, t.Hash)
		}
	}
	for k, v := range ms.peerAuth {
		if _, gone := ms.peerAuthRevoked[v.p.ID]; gone {
			delete(ms.peerAuth, k)
		}
	}
}

func (h *Hub) clearPeerAuth() {
	ms := &h.mesh
	ms.mu.Lock()
	ms.peerAuth = nil
	ms.mu.Unlock()
}

func (h *Hub) isPeerAuthRevoked(id string) bool {
	if h.isDeviceRevoked(id) {
		return true
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	_, ok := ms.peerAuthRevoked[id]
	return ok
}

// isVoiceExtensionPath matches the voice extension endpoints under /api/v1/extensions/{id}/... and legacy
// /api/v1/plugins/{id}/... that support primary-first forwarding with standby local fallback. A call's avatar video
// socket (avatar/ws?call=<ready.avatar.token>) goes with its /ws: when the member's local voice serves the call, the
// center's voice does not know that call and answers 404 (or the center is unreachable), so the video socket falls
// back to the same local voice.
func isVoiceExtensionPath(path string) (extID, leaf string, ok bool) {
	var sub string
	switch {
	case strings.HasPrefix(path, "/api/v1/extensions/"):
		sub = strings.TrimPrefix(path, "/api/v1/extensions/")
	case strings.HasPrefix(path, "/api/v1/plugins/"):
		sub = strings.TrimPrefix(path, "/api/v1/plugins/")
	default:
		return "", "", false
	}
	id, rest, hasSlash := strings.Cut(sub, "/")
	if !hasSlash || id == "" || id == "-" {
		return "", "", false
	}
	switch rest {
	case "info", "models", "voices", "speak", "ws", "avatar/ws":
		return id, rest, true
	default:
		return "", "", false
	}
}

// isExtensionListRequest matches GET /api/v1/extensions and legacy GET /api/v1/plugins.
func isExtensionListRequest(r *http.Request) (key string, ok bool) {
	if r.Method != http.MethodGet {
		return "", false
	}
	switch r.URL.Path {
	case "/api/v1/extensions":
		return "extensions", true
	case "/api/v1/plugins":
		return "plugins", true
	default:
		return "", false
	}
}

// voiceFallbackTrigger is returned from httputil.ReverseProxy.ModifyResponse to abort writing the primary's error
// (or unconfigured /info) response so ErrorHandler can try the member's local voice extension first, while retaining
// the primary's exact response to replay if local fallback is unavailable.
type voiceFallbackTrigger struct {
	status         int
	header         http.Header
	body           []byte
	centerHadSetup bool
}

func (e *voiceFallbackTrigger) Error() string { return "voice fallback to local" }

func shouldFallbackVoiceStatus(status int, peerAuthed bool, body []byte) bool {
	switch status {
	case http.StatusNotFound, http.StatusBadGateway, http.StatusGatewayTimeout:
		return true
	case http.StatusServiceUnavailable:
		if peerAuthed {
			return true
		}
		var e struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &e) == nil {
			switch e.Code {
			case codeTokenStoreUnavailable, codeManagerOffline, codeAuthorizeUnsure:
				return false
			}
		}
		return true
	default:
		return false
	}
}

func voiceInfoNeedsSetup(body []byte) bool {
	var info struct {
		Setup json.RawMessage `json:"setup"`
	}
	if json.Unmarshal(body, &info) != nil || len(info.Setup) == 0 {
		return false
	}
	var s string
	if json.Unmarshal(info.Setup, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	var list []string
	if json.Unmarshal(info.Setup, &list) == nil {
		for _, item := range list {
			if strings.TrimSpace(item) != "" {
				return true
			}
		}
	}
	return false
}

// newPeerVoiceTransport creates a one-shot peer stream transport bounded by dial and response-header timeouts.
// ResponseHeaderTimeout stops applying once 200 or 101 headers arrive, so streaming /speak responses and upgraded
// /ws connections are never interrupted after setup.
func newPeerVoiceTransport(l *peerLink, headerTimeout time.Duration) *http.Transport {
	dialTimeout := voiceForwardDialTimeout
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return l.DialStream(dctx)
		},
		DisableKeepAlives:     true,
		DisableCompression:    true,
		ResponseHeaderTimeout: headerTimeout,
	}
}

// The primary's signed verdict belongs only to this response. A signature must
// never enter the bearer cache or select a different manager during fallback.
func (h *Hub) admitVoiceFallback(w http.ResponseWriter, r *http.Request, verified *principal, unreachable bool, replay func()) (*http.Request, bool) {
	tok, signed, cleaned := httpauth.Credential(r)
	if signed {
		manager := namedManager(r)
		if verified == nil || verified.signed == nil || time.Now().Unix() >= verified.signed.Exp ||
			manager != "" && !h.knownManager(r.Context(), manager) {
			replay()
			return nil, false
		}
	} else if tok == "" {
		if unreachable {
			h.securityError(w, r, http.StatusUnauthorized, "", 0)
		} else {
			replay()
		}
		return nil, false
	}
	var p principal
	var local bool
	if tok != "" {
		p, local, _ = h.lookupToken(r.Context(), tok)
	}
	if !local {
		switch {
		case verified != nil:
			p = *verified
		case unreachable && !signed:
			p, _ = h.lookupPeerAuth(tok)
		}
		if p.Role != roleFull || h.isDeviceRevoked(p.ID) {
			replay()
			return nil, false
		}
	}
	if h.sourceOf(r) == sourcePublic && p.ID == "" {
		h.securityError(w, r, http.StatusForbidden, "master_token_local_only", 0)
		return nil, false
	}
	if !allowed(p, r.Method, r.URL.Path) {
		writeErr(w, http.StatusForbidden, errors.New("this device can only read and answer"))
		return nil, false
	}
	if !local {
		r = cleaned
	}
	return h.admitClient(w, r, p), local
}

// localAuthedAPIHandler returns the member hub's local post-auth API handler (quiesceGate -> extensionAPIs -> api).
func (h *Hub) localAuthedAPIHandler() http.Handler {
	api, _ := h.mesh.localAuthedAPI.Load().(http.Handler)
	return api
}

// stripUnknownLocalManager removes X-Persona-Manager / ?manager= if the request names a manager not present on this
// member hub (for example a center-only manager cached by a client before fallback), so fallback routes to this
// member's local default voice extension.
func (h *Hub) stripUnknownLocalManager(r *http.Request) *http.Request {
	named := namedManager(r)
	if named == "" || h.knownManager(r.Context(), named) {
		return r
	}
	r2 := r.Clone(r.Context())
	r2.Header.Del(ManagerHeader)
	if q := r2.URL.Query(); q.Has(ManagerQuery) {
		q.Del(ManagerQuery)
		r2.URL.RawQuery = q.Encode()
	}
	return r2
}

// localRunningVoiceItems queries this member's own extmgr for locally running kind == "voice" extensions.
func (h *Hub) localRunningVoiceItems(ctx context.Context, p principal, key string, acceptLang string) ([]json.RawMessage, []string) {
	authed := h.localAuthedAPIHandler()
	if authed == nil {
		return nil, nil
	}
	path := "/api/v1/extensions"
	if key == "plugins" {
		path = "/api/v1/plugins"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, nil
	}
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, p))
	bw := newBufferedWriter()
	authed.ServeHTTP(bw, req)
	if bw.status != http.StatusOK {
		return nil, nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(bw.body.Bytes(), &top) != nil {
		return nil, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(top[key], &items) != nil {
		return nil, nil
	}
	var out []json.RawMessage
	var ids []string
	for _, raw := range items {
		var meta struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" && meta.Status == "running" && meta.ID != "" {
			out = append(out, raw)
			ids = append(ids, meta.ID)
		}
	}
	return out, ids
}

// fallbackWriter buffers only response headers until WriteHeader decides whether the local voice fallback succeeded
// (2xx, 101 Switching Protocols, or definitive 400/403). On commit it streams directly to w (zero body buffering for
// /speak and full Hijacker pass-through for /ws); on local 401/404/502/503 it discards silently so the caller can
// replay the primary hub's original response.
type fallbackWriter struct {
	w         http.ResponseWriter
	header    http.Header
	decided   bool
	committed bool
	rejected  bool
	status    int
}

func newFallbackWriter(w http.ResponseWriter) *fallbackWriter {
	return &fallbackWriter{w: w, header: http.Header{}}
}

func (f *fallbackWriter) Header() http.Header {
	if f.committed {
		return f.w.Header()
	}
	return f.header
}

func (f *fallbackWriter) WriteHeader(code int) {
	if f.decided {
		return
	}
	f.decided = true
	f.status = code
	commit := code == http.StatusSwitchingProtocols || (code >= 200 && code < 300) ||
		code == http.StatusBadRequest || code == http.StatusForbidden
	if !commit {
		f.rejected = true
		return
	}
	copyHeader(f.w.Header(), f.header)
	f.committed = true
	f.w.WriteHeader(code)
}

func (f *fallbackWriter) Write(b []byte) (int, error) {
	if !f.decided {
		f.WriteHeader(http.StatusOK)
	}
	if f.rejected {
		return len(b), nil
	}
	return f.w.Write(b)
}

func (f *fallbackWriter) Flush() {
	if f.committed {
		_ = http.NewResponseController(f.w).Flush()
	}
}

func (f *fallbackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	f.decided = true
	f.committed = true
	return http.NewResponseController(f.w).Hijack()
}

func (f *fallbackWriter) Unwrap() http.ResponseWriter { return f.w }

// writeReplay writes a center's answer kept for a fallback that did not happen. A principal verdict was taken
// already; a refusal stays for memberForward's codeWriter, which strips it.
func writeReplay(w http.ResponseWriter, status int, header http.Header, body []byte) {
	for k, v := range header {
		if strings.EqualFold(k, hdrPeerAuth) && !slices.Equal(v, []string{peerAuthRefused}) {
			continue
		}
		w.Header()[k] = slices.Clone(v)
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (h *Hub) writeCenterUnreachable(w http.ResponseWriter, r *http.Request) {
	c := h.centerID()
	name := h.hubNameOf(c)
	if name == "" {
		name = shortID(c)
	}
	writeCode(w, http.StatusServiceUnavailable, "center_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.center_unreachable", i18n.Args{"name": name}),
		map[string]any{"center": map[string]any{"hub_id": c, "name": name}})
}

// serveMemberVoiceRoute handles /api/v1/{extensions,plugins}/{id}/{info,models,voices,speak,ws,avatar/ws} on a standby member:
// tries the primary hub first with bounded dial/header timeouts and falls back to the member's local running voice
// extension when forwarding fails or the primary's voice is unavailable.
func (h *Hub) serveMemberVoiceRoute(w http.ResponseWriter, r, r2 *http.Request, next http.Handler, extID, leaf string) {
	var bodyBytes []byte
	var bufferedBody bool
	if leaf == "speak" && r.Body != nil && r.Body != http.NoBody && r.ContentLength <= voiceSpeakBodyLimit {
		b, err := io.ReadAll(io.LimitReader(r.Body, voiceSpeakBodyLimit+1))
		if err == nil && len(b) <= voiceSpeakBodyLimit {
			_ = r.Body.Close()
			bodyBytes = b
			bufferedBody = true
			r2.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			r2.ContentLength = int64(len(bodyBytes))
			r2.TransferEncoding = nil
		} else if err == nil {
			// Oversized payload: stream once to primary without buffering.
			orig := r.Body
			r2.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(b), orig), orig}
		}
	}

	tok, _, _ := httpauth.Credential(r)
	var justVerified *principal
	var replay *voiceFallbackTrigger
	var centerErr error
	var centerUnreachable bool
	var fallbackNeeded bool

	c := h.centerID()
	l := h.nextLink(c)
	if l == nil || l.Proxy == nil {
		centerUnreachable = true
		fallbackNeeded = true
	} else if meshTTLOf(r2.Context()) <= 1 {
		writeCode(w, http.StatusLoopDetected, "mesh_loop", i18n.T(h.requestLang(r), "hub-peer_http.loop"), nil)
		return
	} else {
		headerTimeout := voiceForwardHeaderTimeout
		if leaf == "speak" {
			headerTimeout = voiceSpeakHeaderTimeout
		}
		tr := newPeerVoiceTransport(l, headerTimeout)
		defer tr.CloseIdleConnections()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
				compat.SetHeader(pr.Out.Header, hdrPeerTTL, itoa(meshTTLOf(pr.In.Context())-1))
				pr.Out.Header.Del("X-Forwarded-For")
			},
			Transport:     tr,
			FlushInterval: -1,
			ModifyResponse: func(res *http.Response) error {
				if rawAuth := res.Header.Get(hdrPeerAuth); rawAuth != "" && rawAuth != peerAuthRefused { // a refusal is memberForward's
					res.Header.Del(hdrPeerAuth)
					if p, ok := decodePeerAuth(rawAuth); ok {
						pCopy := p
						justVerified = &pCopy
						h.cachePeerAuth(tok, p)
					}
				}
				if res.StatusCode == http.StatusSwitchingProtocols {
					res.Header.Del(hdrPeerAuth) // written past codeWriter: no verdict of any kind goes on to the client
					return nil
				}
				if res.StatusCode == http.StatusOK {
					if leaf == "info" && res.Header.Get("Content-Encoding") == "" {
						b, err := io.ReadAll(io.LimitReader(res.Body, voiceFallbackBodyLimit+1))
						if err == nil && len(b) <= voiceFallbackBodyLimit {
							if voiceInfoNeedsSetup(b) {
								return &voiceFallbackTrigger{
									status:         res.StatusCode,
									header:         res.Header.Clone(),
									body:           b,
									centerHadSetup: true,
								}
							}
							res.Body = io.NopCloser(bytes.NewReader(b))
						} else if err == nil {
							res.Body = struct {
								io.Reader
								io.Closer
							}{io.MultiReader(bytes.NewReader(b), res.Body), res.Body}
						}
					}
					return nil
				}
				if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusBadGateway ||
					res.StatusCode == http.StatusServiceUnavailable || res.StatusCode == http.StatusGatewayTimeout {
					b, _ := io.ReadAll(io.LimitReader(res.Body, voiceFallbackBodyLimit))
					if shouldFallbackVoiceStatus(res.StatusCode, justVerified != nil, b) {
						return &voiceFallbackTrigger{
							status: res.StatusCode,
							header: res.Header.Clone(),
							body:   b,
						}
					}
					res.Body = io.NopCloser(bytes.NewReader(b))
				}
				return nil
			},
			ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
				if r.Context().Err() != nil {
					return
				}
				var trig *voiceFallbackTrigger
				if errors.As(err, &trig) {
					replay = trig
					fallbackNeeded = true
					return
				}
				centerErr = err
				centerUnreachable = true
				fallbackNeeded = true
			},
		}
		// Go's HTTP/1 server would close the body as the answer starts, while the proxy may still read it:
		// docs/lessons/server.md, "A reverse proxy behind an HTTP/1 server enables full duplex".
		_ = http.NewResponseController(w).EnableFullDuplex()
		proxy.ServeHTTP(w, r2)
	}

	if !fallbackNeeded || r.Context().Err() != nil {
		return
	}

	replayCenter := func() {
		switch {
		case replay != nil:
			writeReplay(w, replay.status, replay.header, replay.body)
		case centerErr != nil:
			writeCode(w, http.StatusBadGateway, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": centerErr.Error()}), nil)
		default:
			h.writeCenterUnreachable(w, r)
		}
	}

	r, local := h.admitVoiceFallback(w, r, justVerified, centerUnreachable, replayCenter)
	if r == nil {
		return
	}
	p := principalOf(r.Context())
	// Only fall back locally when extID is an actually running local voice extension (never alias or expose non-voice extensions).
	_, runningVoiceIDs := h.localRunningVoiceItems(r.Context(), p, "extensions", r.Header.Get("Accept-Language"))
	if !slices.Contains(runningVoiceIDs, extID) {
		replayCenter()
		return
	}

	localReq := r.Clone(r.Context())
	if p.signed == nil {
		localReq = h.stripUnknownLocalManager(localReq)
	}
	if bufferedBody {
		localReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		localReq.ContentLength = int64(len(bodyBytes))
		localReq.TransferEncoding = nil
	}

	invokeLocal := func(dst http.ResponseWriter) {
		if local {
			next.ServeHTTP(dst, localReq)
			return
		}
		authed := h.localAuthedAPIHandler()
		if authed == nil {
			dst.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		h.observeClientRequest(authed, httpauth.AuthenticatedWriter(dst, p.signed != nil), localReq, p)
	}

	// When center returned 200 /info with setup reasons, only replace it if local /info is 200 and configured (no setup).
	if replay != nil && replay.centerHadSetup {
		bw := newBufferedWriter()
		invokeLocal(bw)
		if bw.status == http.StatusOK && !voiceInfoNeedsSetup(bw.body.Bytes()) {
			writeReplay(w, bw.status, bw.header, bw.body.Bytes())
			return
		}
		replayCenter()
		return
	}

	fw := newFallbackWriter(w)
	invokeLocal(fw)
	if !fw.committed {
		replayCenter()
	}
}

// serveMemberExtensionList handles GET /api/v1/{extensions,plugins} on a standby member:
//   - If the primary returns 200 with a running kind == "voice" extension, returns the primary's answer verbatim.
//   - If the primary returns 200 with no running voice extension (and no unknown specific manager was requested),
//     supplements the list with this member's locally running voice extension(s) so clients can discover fallback voice.
//   - If the primary is unreachable / times out / returns 502/503/504, returns 200 with this member's locally running
//     voice extension(s) (if any and the caller is authenticated), else replays the primary's original error.
func (h *Hub) serveMemberExtensionList(w http.ResponseWriter, r, r2 *http.Request, key string) {
	tok, _, _ := httpauth.Credential(r)
	var justVerified *principal
	var centerStatus int
	var centerHeader http.Header
	var centerBody []byte
	var centerErr error
	var centerUnreachable bool

	c := h.centerID()
	l := h.nextLink(c)
	if l == nil || l.Proxy == nil {
		centerUnreachable = true
	} else if meshTTLOf(r2.Context()) <= 1 {
		writeCode(w, http.StatusLoopDetected, "mesh_loop", i18n.T(h.requestLang(r), "hub-peer_http.loop"), nil)
		return
	} else {
		tr := newPeerVoiceTransport(l, voiceForwardHeaderTimeout)
		defer tr.CloseIdleConnections()
		bw := newBufferedWriter()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
				compat.SetHeader(pr.Out.Header, hdrPeerTTL, itoa(meshTTLOf(pr.In.Context())-1))
				pr.Out.Header.Del("X-Forwarded-For")
			},
			Transport:     tr,
			FlushInterval: -1,
			ModifyResponse: func(res *http.Response) error {
				if rawAuth := res.Header.Get(hdrPeerAuth); rawAuth != "" && rawAuth != peerAuthRefused { // a refusal is memberForward's
					res.Header.Del(hdrPeerAuth)
					if p, ok := decodePeerAuth(rawAuth); ok {
						pCopy := p
						justVerified = &pCopy
						h.cachePeerAuth(tok, p)
					}
				}
				return nil
			},
			ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
				if r.Context().Err() != nil {
					return
				}
				centerErr = err
				centerUnreachable = true
			},
		}
		proxy.ServeHTTP(bw, r2)
		if r.Context().Err() != nil {
			return
		}
		if !centerUnreachable {
			centerStatus = bw.status
			if centerStatus == 0 {
				centerStatus = http.StatusOK
			}
			centerHeader = bw.header
			centerBody = bw.body.Bytes()
		}
	}

	replayCenter := func() {
		switch {
		case !centerUnreachable:
			writeReplay(w, centerStatus, centerHeader, centerBody)
		case centerErr != nil:
			writeCode(w, http.StatusBadGateway, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": centerErr.Error()}), nil)
		default:
			h.writeCenterUnreachable(w, r)
		}
	}

	// Non-fallback responses (e.g. 401/403/400/429) pass through unchanged.
	if !centerUnreachable && centerStatus != http.StatusOK && !shouldFallbackVoiceStatus(centerStatus, justVerified != nil, centerBody) {
		replayCenter()
		return
	}

	// Primary returned 200: check whether it already lists a running voice extension.
	if !centerUnreachable && centerStatus == http.StatusOK {
		// Respect explicit non-local single-manager queries (e.g. Settings inspecting a specific center-only manager).
		if named := namedManager(r); named != "" && !h.knownManager(r.Context(), named) {
			replayCenter()
			return
		}
		var top map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(centerBody, &top) != nil || json.Unmarshal(top[key], &items) != nil {
			replayCenter()
			return
		}
		for _, raw := range items {
			var meta struct {
				Kind   string `json:"kind"`
				Status string `json:"status"`
			}
			if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" && meta.Status == "running" {
				replayCenter()
				return
			}
		}
		r, _ := h.admitVoiceFallback(w, r, justVerified, false, replayCenter)
		if r == nil {
			return
		}
		localVoice, localIDs := h.localRunningVoiceItems(r.Context(), principalOf(r.Context()), key, r.Header.Get("Accept-Language"))
		if len(localVoice) == 0 {
			replayCenter()
			return
		}
		merged := mergeLocalVoiceExtensions(items, localVoice, localIDs)
		listJSON, err := json.Marshal(merged)
		if err != nil {
			replayCenter()
			return
		}
		top[key] = listJSON
		out, err := json.Marshal(top)
		if err != nil {
			replayCenter()
			return
		}
		copyHeader(w.Header(), centerHeader)
		w.Header().Del(hdrPeerAuth)
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
		return
	}

	// Primary unreachable or returned fallback-eligible error: serve local running voice extensions if authenticated.
	r, _ = h.admitVoiceFallback(w, r, justVerified, centerUnreachable, replayCenter)
	if r == nil {
		return
	}
	localVoice, _ := h.localRunningVoiceItems(r.Context(), principalOf(r.Context()), key, r.Header.Get("Accept-Language"))
	if len(localVoice) == 0 {
		replayCenter()
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var resp localVoiceListResponse
	if key == "plugins" {
		resp.Plugins = localVoice
	} else {
		resp.Extensions = localVoice
	}
	writeJSON(w, resp)
}

type localVoiceListResponse struct {
	Extensions []json.RawMessage `json:"extensions,omitempty"`
	Plugins    []json.RawMessage `json:"plugins,omitempty"`
}

// mergeLocalVoiceExtensions overlays running local voice extensions onto a primary extension list that has no running
// voice extension: replaces any non-running voice entry with the same id and appends any remaining local voice entries.
func mergeLocalVoiceExtensions(primary, localVoice []json.RawMessage, localIDs []string) []json.RawMessage {
	byID := make(map[string]json.RawMessage, len(localIDs))
	for i, id := range localIDs {
		byID[id] = localVoice[i]
	}
	used := map[string]bool{}
	out := make([]json.RawMessage, 0, len(primary)+len(localVoice))
	for _, raw := range primary {
		var meta struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" {
			if rep, ok := byID[meta.ID]; ok && !used[meta.ID] {
				out = append(out, rep)
				used[meta.ID] = true
				continue
			}
		}
		out = append(out, raw)
	}
	for i, id := range localIDs {
		if !used[id] {
			out = append(out, localVoice[i])
		}
	}
	return out
}
