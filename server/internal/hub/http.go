package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/extterminal"
	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/files/servemime"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/lookupload"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/reviewshares"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/hub/startplan"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// nodeOutdated recognizes the historical unknown-method prefix independently of its RPC code.
func (h *Hub) nodeOutdated(w http.ResponseWriter, r *http.Request, err error, key string, args i18n.Args) bool {
	var re *rpc.Error
	if key == "" || !errors.As(err, &re) || !strings.HasPrefix(re.Message, "unknown method") {
		return false
	}
	writeErrCode(routeLanguageWriter{ResponseWriter: w, language: h.requestLang(r)}, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err(key, args))
	return true
}

func (h *Hub) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", h.health)
	mux.HandleFunc("GET /api/v1/ready", h.ready)
	mux.HandleFunc("GET /api/v1/health/deep", h.healthDeep)
	mux.HandleFunc("GET /healthz", h.healthz)
	passwordAPI, browserAPI := h.passwordLoginHandler(), h.browserLoginHandler()
	mux.Handle("POST /api/v1/web-boot-errors", httpauth.NewWebBootErrorHandler(authSourceKey, maskedSource, h.logf))
	h.registerPasswordLoginRoutes(mux, passwordAPI)
	h.registerBrowserLoginRoutes(mux, browserAPI)
	h.extensionLoopbackAuthRoutes(mux)
	api := http.NewServeMux()
	h.apiMux = api
	h.registerAPIRoutes(api)
	// Members check ingress before forwarding to the center's shared API.
	authedAPI := h.quiesceGate(h.extensionAPIs(jsonRouteErrors(api), api))
	h.mesh.localAuthedAPI.Store(authedAPI)
	protected := h.centerArtifacts(h.sharing().CenterSharing(h.auth(authedAPI)))
	centerAPI := h.centerSignInIdentity(httpauth.CenterLogins(browserAPI, passwordAPI, protected))
	h.mesh.centerAPI.Store(centerAPI)
	appAPI := h.gate(h.memberForward(centerAPI))
	h.busRoutes(mux)
	h.managerJoinRoutes(mux)
	h.managerInstallRoutes(mux) // GET /i/<code>: the install script (managers_install.go)
	reviewshares.RegisterPageRoutes(mux, h.serveReviewSite)
	mux.Handle("/api/", appAPI)
	mux.Handle("/", h.adminRoutes(mux, appAPI, h.webHandler(filepath.Join(h.cfg.dir, "web"))))
	local := h.plaintextLoopbackOnly(h.peerComponent().LinkTunnelDispatcher(jsonRouteErrors(mux)))
	shared := h.artifactsDispatcher(h.sharing().SharingDispatcher(local))
	root := h.previewDispatcher(h.outerLayers(h.privateNetworkOnly(shared)))
	probe := h.readOnlySessionDeps().ProbeHandler(webApp(filepath.Join(h.cfg.dir, "web")))
	root = httpauth.ProbeIngress(root, h.privateNetworkOnly(h.plaintextLoopbackOnly(h.transportGate(probe))))
	tunnelBase := hubedge.IdleBodies(root)
	h.tunnel.Handler.Store(&tunnelBase)
	return root
}

func (h *Hub) registerAPIRoutes(api *http.ServeMux) {
	if h.upd != nil {
		updateprogram.RegisterRoutes(api, h.upd.RoutesDeps())
	}
	api.HandleFunc("GET /api/v1/hub/errors/summary", h.hubErrorSummary)
	api.HandleFunc("GET /api/v1/hub/traces", h.hubTraces)
	api.HandleFunc("GET /api/v1/hub/traces/{id}", h.hubTraces)
	register := func(groups ...func(*http.ServeMux)) {
		for _, routes := range groups {
			routes(api)
		}
	}
	httpauth.RegisterRecoveryRoutes(api, httpauth.RecoveryDeps{
		Service: h.recoveryForRequest,
		Principal: func(r *http.Request) (string, bool) {
			who := principalOf(r.Context())
			return who.ID, who.Role == roleFull
		},
		Logf: h.logf,
	})
	register(h.changelogRoutes, h.machineRoutes, h.machineSSHRoutes, h.machineTrustRoutes, h.machineRenameRoutes)
	machineremove.RegisterRoutes(api, h.machineRemoveDeps())
	sharing := h.sharing()
	register(h.deviceRoutesRelayed, sharing.SharingRoutes, sharing.RegisterSiteRoutes)
	reviewshares.RegisterOwnerRoutes(api, h.reviewOwnerDeps())
	artifactapp.RegisterRoutes(api, h.artifactRoutesDeps())
	artifactapp.RegisterStateRoutes(api, h.artifactStateRoutesDeps())
	register(h.fileRoutes, h.machineFileRoutes, h.gitRoutes)
	register(h.agentSettingsRoutes, h.sessionRoutes, h.paneRoutes, h.nodeDoctorRoutes)
	register(h.machineProcRoutes, h.machineToolchainRoutes, h.machineServicesRoutes, h.machineNetworkRoutes, h.machineStorageRoutes, h.nodeUpdateRelayRoutes)
	api.HandleFunc("GET /api/v1/interactions", func(w http.ResponseWriter, r *http.Request) {
		pendingCards, _ := h.reported.cards.Snapshot()
		ixs := visibleInteractions(pendingCards, h.requestHasElicitation(r))
		if !h.requestHasApprovalMirrors(r) {
			ixs = slices.DeleteFunc(ixs, func(ix proto.Interaction) bool { return ix.MirrorOf != "" })
		}
		if restrictedAgentData(r) {
			em := extensionManager(r)
			ro := principalOf(r.Context()).Role == roleReadOnly
			ixs = slices.DeleteFunc(ixs, func(ix proto.Interaction) bool {
				return em != "" && cmp.Or(ix.Manager, assistantwire.AssistantID) != em ||
					ix.Private ||
					(ro && ix.ToolName == proto.SecretHandoffTool) ||
					h.spacesHidden(r) && h.hiddenFromExtensions(ix)
			})
		}
		writeJSON(w, map[string]any{"interactions": h.withMuted(h.toldTo(r).Cards(ixs))})
	})
	api.HandleFunc("GET /api/v1/ops/{id}", h.getClientOp)
	register(h.fleetRoutesRelayed, h.phoneWriteRoutes, h.phonePrimaryRoutes, h.deviceRoutes)
	push.RegisterRoutes(api, h.pushDeviceDeps())
	push.RegisterWebPushRoutes(api, h.webPushDeps())
	register(h.live.routes, h.metricsRoutesRelayed, h.lockTestRoutes)
	register(h.assistantRoutes, h.readSettingsRoutes, h.pinRoutes, h.notifyRoutes, h.pushGradingLegacyRoutes)
	push.RegisterGradingRoutes(api, h.pushGradingDeps())
	register(h.accountLanguageRoutes, h.fleetAutonomyRoutes)
	httpauth.RegisterDevicePrefRoutes(api, devicePrefsHubHost{h})
	personas.RegisterRoutes(api, h.personaDeps())
	lookupload.RegisterRoutes(api, h.lookUploadDeps())
	register(h.usageRoutesRelayed, h.transferRoutesRelayed, h.inboxRoutesRelayed, h.extensionRoutesRelayed, h.contentSearchRouteRelayed)
	api.HandleFunc("GET /api/v1/ws", h.serveWS)
	register(h.tokenRoutes, h.readOnlySessionRoutes, h.portRoutes, h.pairRoutes, func(api *http.ServeMux) {
		httpauth.RegisterLinkRoutingRoutes(api, httpauth.NewLinkRouting(func(fn func(http.ResponseWriter, *http.Request, httpauth.LinkMachine)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				fn(w, r, httpauth.MachineAdapter(m.call, m.announces))
			})
		}, func(r *http.Request) bool { return userDeviceWrite(principalOf(r.Context())) }, func(r *http.Request, mid string) string { return principalOf(r.Context()).ID + "|" + mid }, func(r *http.Request, mid, action string, raw []byte) {
			h.machineAudit(r.Context(), mid, action, trustActor(principalOf(r.Context())), raw)
		}, callErr))
	})
	previeworigin.RegisterRoutes(api, h.previewDeps())
	register(h.managerRoutes, h.linkRoutes, h.publicRoutes, h.androidAppRoutes, h.peerRoutes, h.runtimeCLIRoutes)
	register(h.componentRoutes)
}

func (h *Hub) outerLayers(routes http.Handler) http.Handler {
	return httpauth.AuthMarks(compatibilityRequests(gzipResponses(h.logf, logRequests(h, recoverPanics(h, routes)))))
}

func (h *Hub) authRateLimited(w http.ResponseWriter, r *http.Request, extension bool) bool {
	key, now := authSourceKey(r), time.Now()
	retry := h.devtok.failures.retry(key, now, h.cfg.Security)
	if extension {
		retry = max(retry, h.devtok.extFailures.retry(key, now, h.cfg.Security))
	}
	if peer := authProxyPeerKey(r); peer != "" {
		retry = max(retry, h.devtok.proxyFailures.retry(peer, now, h.publicAdminLimits()))
		if extension {
			retry = max(retry, h.devtok.proxyExtFailures.retry(peer, now, h.publicAdminLimits()))
		}
	}
	if retry > 0 {
		retryAfter(w, retry)
		h.securityError(w, r, http.StatusTooManyRequests, "rate_limited", 0)
	}
	return retry > 0
}

func (h *Hub) authFailed(r *http.Request, extension bool) int {
	failed, total := &h.devtok.failures, &h.devtok.proxyFailures
	if extension {
		failed, total = &h.devtok.extFailures, &h.devtok.proxyExtFailures
	}
	now := time.Now()
	count := failed.fail(authSourceKey(r), now, h.cfg.Security)
	if peer := authProxyPeerKey(r); peer != "" {
		total.fail(peer, now, h.publicAdminLimits())
	}
	return count
}

// authFailure is what every failed credential from the internet goes through, once the credential has been checked
// (#25557): a blocked source or proxy is refused 429 (refused true, the response written); otherwise the failure is
// counted and failures is the source's count for the caller's refusal. Requests that are not public, and those a mesh
// member forwarded (it counts them itself, peer_http.go memberForward), are neither refused nor counted here. presented:
// the request carried a credential this hub read and refused (not a request without one); only then is the member
// told to count it (peerAuthRefused).
func (h *Hub) authFailure(w http.ResponseWriter, r *http.Request, extension, presented bool) (failures int, refused bool) {
	if _, forwarded := forwardedOf(r); forwarded {
		if presented {
			federation.NotePeerAuthRefused(r.Context())
		}
		return 0, false
	}
	if h.sourceOf(r) != sourcePublic {
		return 0, false
	}
	if h.authRateLimited(w, r, extension) {
		return 0, true
	}
	return h.authFailed(r, extension), false
}

func (h *Hub) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == extwire.ComponentNotifyPath &&
			strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+busTokenPrefix) {
			ident, ok := h.busCaller(w, r, bus.RoleComponent)
			if ok {
				w.Header().Set("Cache-Control", "no-store")
				p := principal{ID: ident.ID, Name: ident.Name, Role: ident.Role}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
			}
			return
		}
		public := h.sourceOf(r) == sourcePublic
		tok, signedAuth, r := httpauth.Credential(r)
		if tok == "" && httpauth.ReadOnlySessionRoute(r.URL.Path) {
			if r2, handled, authorized := h.tryAdminReadOnlyAuth(w, r); handled {
				if !authorized {
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				h.observeClientRequest(next, w, r2, principal{Role: "admin"})
				return
			}
		}
		// Extension failures use a separate budget so a manager's extensions cannot lock out user devices.
		ext := strings.HasPrefix(tok, extTokenPrefix)
		webBundle := h.isWebBundleOwnerRoute(r)
		if _, forwarded := forwardedOf(r); webBundle && (forwarded || ext || strings.HasPrefix(tok, viewLinkPrefix)) {
			refuseWebBundleOwner(w)
			return
		}
		// A manager's proof is read here and goes no further: not to a manager, a log or anything that copies headers.
		proof, r := httpauth.TakeManagerProof(r)
		// An offline manager cannot verify its extension proof. Return a retryable result without charging the address.
		if ext && public && h.proofOfAManagerAway(r.Context(), proof) {
			retryAfter(w, 5*time.Second)
			httpauth.MarkRefused(w, r, extwire.RefusedManagerOffline)
			h.securityError(w, r, http.StatusServiceUnavailable, codeManagerOffline, 0)
			return
		}
		var p principal
		var ok, sure bool
		if forwardedLocal(r) {
			p, ok = principal{Role: roleFull}, true
		} else if signedAuth {
			var err error
			if p, ok, err = h.verifySignedURL(r); err != nil {
				retryAfter(w, 5*time.Second)
				h.securityError(w, r, http.StatusServiceUnavailable, codeTokenStoreUnavailable, 0)
				return
			}
		} else if ext {
			p, ok, p.extOpens, p.extScope, sure = h.authorizeExtension(r.Context(), tok, r)
		} else {
			var err error
			if p, ok, err = h.lookupToken(r.Context(), tok); err != nil {
				// A store failure must not cause paired apps to forget valid credentials.
				retryAfter(w, 5*time.Second)
				h.securityError(w, r, http.StatusServiceUnavailable, codeTokenStoreUnavailable, 0)
				return
			}
		}
		if !ok && ext && !sure && (!public || h.proofVouches(r, proof, tok)) {
			// Count unverified public traffic, but let a vouched-for caller retry when its manager is unavailable.
			retryAfter(w, 5*time.Second)
			h.securityError(w, r, http.StatusServiceUnavailable, codeAuthorizeUnsure, 0)
			return
		}
		if !ok {
			failures, refused := h.authFailure(w, r, ext, tok != "" || signedAuth)
			if refused {
				return
			}
			if ext && sure { // nobody's: a manager's relay holds its extensions' requests till its next bus connection
				if h.proofNamesAnAwayManager(r.Context(), proof) {
					// Still enrolled but unreachable: the relay may turn the 401 into a retryable 503. Revocation
					// removes the roster identity first, so its token refusal stays terminal.
					httpauth.MarkRefused(w, r, extwire.RefusedManagerOffline)
				} else {
					httpauth.MarkRefused(w, r, extwire.RefusedToken)
				}
			}
			h.securityError(w, r, http.StatusUnauthorized, "", failures)
			return
		}
		if p.ptc != nil && httpauth.PTCRouteRefused(h.apiMux, r) { // a ptc_ credential reaches the integration routes only
			h.securityError(w, r, http.StatusForbidden, "route_forbidden", 0)
			return
		}
		if public && p.ID == "" {
			h.securityError(w, r, http.StatusForbidden, "master_token_local_only", 0)
			return
		}
		if webBundle && p.Role != roleFull {
			refuseWebBundleOwner(w)
			return
		}
		if p.Role == roleExtension {
			// Public extensions must also present a fresh, single-use manager proof.
			if public {
				switch h.extensionProof(r, proof, tok, p.Manager) {
				case proofOK:
				case proofSkew:
					h.securityError(w, r, http.StatusForbidden, codeClockSkew, 0)
					return
				case proofReplayed:
					h.securityError(w, r, http.StatusForbidden, codeProofReplayed, 0)
					return
				case proofBusy:
					retryAfter(w, extwire.ProofWindow)
					h.securityError(w, r, http.StatusTooManyRequests, codeProofBusy, 0)
					return
				default:
					failures, refused := h.authFailure(w, r, ext, true)
					if refused {
						return
					}
					h.securityError(w, r, http.StatusForbidden, "extension_token_local_only", failures)
					return
				}
			}
			if ok, scope := p.extOpens, p.extScope; !ok {
				if scope == extwire.ScopeAgentsPermissionMode { // audited like every refused mode (extension_modes.go)
					h.refuseModeScope(w, r, p)
					return
				}
				body := errorBody(http.StatusForbidden, "permission_denied", errors.New("this extension was not granted this part of the hub's API"))
				if scope != "" {
					body["scope"] = scope
				}
				writeErrorBody(w, http.StatusForbidden, body)
				return
			}
			// Its manager's machines, sessions and cards only (ownership.go extensionReach).
			if err := h.extensionReach(r, p); err != nil {
				writeErrCode(w, http.StatusForbidden, codeOtherManager, err)
				return
			}
		} else if p.Role == roleScoped {
			if !h.authorizeScopedDevice(w, r, p) {
				return
			}
		} else if p.Role == roleReadOnly {
			if !h.readOnlyPrincipalAllowed(p.Kind) {
				h.disconnectReadOnlyClients()
				h.securityError(w, r, http.StatusForbidden, "readonly_sessions_disabled", 0)
				return
			}
			if !h.authorizeReadOnly(w, r, p) {
				return
			}
		} else if p.ptc == nil && !allowed(p, r.Method, r.URL.Path) { // ptc_: already held to its routes above
			msg := "this device can only read and answer"
			if p.Role == roleLink || p.Role == roleLinkPair {
				msg = "a Persona Link credential only opens its machine's link"
			} else if p.Role == federation.RolePeer || p.Role == federation.RolePeerPair {
				msg = "a peer credential only opens the mesh link"
			}
			writeErr(w, http.StatusForbidden, errors.New(msg))
			return
		}
		// Only the user's own device may send messaging writes.
		if httpauth.RefuseMessagingWrite(w, r, userDeviceWrite(p), h.spoken(p, r, nil)) {
			return
		}
		if r = h.admitClient(w, r, p); r == nil {
			return
		}
		if p.registeredDevice && !signedAuth {
			h.touchDeviceToken(p.ID)
		}
		federation.NotePeerAuth(r.Context(), peerIdentityOf(p))
		if p.PairHash != "" && r.URL.Path == "/api/v1/ws" {
			ctx, cancel := h.pairContext(r.Context(), p)
			defer cancel()
			r = r.WithContext(ctx)
		} else if !p.ExpiresAt.IsZero() && r.URL.Path != "/api/v1/ws" {
			ctx, cancel := expiringContext(r.Context(), p.ExpiresAt)
			defer cancel()
			r = r.WithContext(ctx)
		}
		// Live responses default to no-store. Media can opt back into caching unless authenticated by a short-lived signed URL.
		w = httpauth.AuthenticatedWriter(w, signedAuth)
		h.observeClientRequest(next, w, r, p)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status          int
	securityFailure bool
	lang            i18n.Lang
	why             string // what the hub's own server error said, for its request line (NoteError)
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	httpauth.NoteHubAuthStatus(s.Header(), code, s.securityFailure)
	s.ResponseWriter.WriteHeader(code)
}

// NoteError captures the hub's own error details without inspecting a relayed response.
func (s *statusWriter) NoteError(status int, body map[string]any) {
	if status >= 500 {
		s.why = loggedError(body)
	}
}

// Lang is the request's language: apierr writes an i18n.Message error in it.
func (s *statusWriter) Lang() i18n.Lang { return s.lang }

// Unwrap lets websocket.Accept reach the underlying Hijacker.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (h *Hub) hubTraces(w http.ResponseWriter, r *http.Request) {
	h.bus.mu.Lock()
	targets := make([]hubhealth.TraceManagerTarget, 0, len(h.bus.current))
	for id, conn := range h.bus.current {
		if conn == nil || conn.ident.Role == bus.RoleComponent {
			continue
		}
		c := conn
		targets = append(targets, hubhealth.NewTraceManagerTarget(id, func(ctx context.Context, q assistantwire.TraceQuery) (assistantwire.TraceQueryResult, error) {
			var out assistantwire.TraceQueryResult
			err := c.Call(ctx, assistantwire.MethodDebugTraceQuery, q, &out)
			return out, err
		}))
	}
	h.bus.mu.Unlock()
	hubhealth.ServeTraceQuery(w, r, h.hubID(), nil, targets)
}

// logRequests records the safe query shape, status and request ID for failed and slow requests.
func logRequests(h *Hub, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		client := headerClient(r)
		rctx, slot := causaltrace.BeginRequest(context.WithValue(r.Context(), requestClientKey{}, client))
		id := requestID(r.Header.Get("X-Client-Request-Id"))
		w.Header().Set("X-Request-Id", id)
		// the language of this response's text for people: its Accept-Language, else the user's (locale.go)
		lang := i18n.FromRequest(r).Or(h.userLang())
		r = r.WithContext(i18n.With(rctx, lang))
		sw := &statusWriter{ResponseWriter: w, status: 200, lang: lang}
		next.ServeHTTP(sw, r)
		snap := hubhealth.RequestSnapshot(slot, r.Pattern, sw.status, start, func() bool { return h.sourceOf(r) != sourcePublic })
		if !longLived(r) {
			hubhealth.FinishHTTPRequestSpan(nil, snap, h.hubID(), loggedPath(r.URL.Path), sw.status, start)
		}
		// Auth and ingress refusals are logged by securityError (masked, rate limited), WebSocket ones included.
		if !sw.securityFailure && (sw.status >= 400 || (!longLived(r) && time.Since(start) > 2*time.Second)) {
			path, hideQuery := requestLogPath(r.URL.Path)
			if !hideQuery {
				path = r.URL.EscapedPath() + httpauth.LoggedQueryShape(r.URL.RawQuery)
			}
			why := ""
			if sw.status >= 500 {
				why = sw.why
			}
			traceSuffix := ""
			if snap.ClientObserved() {
				traceSuffix = fmt.Sprintf(" trace_id=%s lineage_id=%s", snap.TraceID(), snap.LineageID())
			}
			if client.Platform != "" {
				h.logf("[%s] %s %s -> %d (%s) client=%q%s%s", id, r.Method, path, sw.status, time.Since(start).Round(time.Millisecond), client.Platform+"/"+client.Version, why, traceSuffix)
			} else {
				h.logf("[%s] %s %s -> %d (%s)%s%s", id, r.Method, path, sw.status, time.Since(start).Round(time.Millisecond), why, traceSuffix)
			}
		}
	})
}

// loggedErrorText bounds the text a server error's request line shows.
const loggedErrorText = 300

// loggedError formats a bounded single-line code and detail for a hub-generated error.
func loggedError(body map[string]any) string {
	return hubhealth.FormatLoggedError(body, loggedErrorText)
}

// loggedPath is a request's path as the log may show it, with share capabilities and install codes masked.
func loggedPath(p string) string {
	path, _ := requestLogPath(p)
	return path
}

// requestLogPath also tells the request logger when to omit the query on a credential-bearing route.
func requestLogPath(p string) (path string, hideQuery bool) {
	for _, prefix := range []string{"/share/", publicshare.AgentSharePrefix, publicArtifactSitePrefix, publicArtifactPreviewPrefix, assistantwire.HealthCatalogMediaPrefix} {
		if strings.HasPrefix(p, prefix) {
			return prefix + "<capability>", true
		}
	}
	for _, prefix := range []string{"/s/", "/p/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			tok, _, _ := strings.Cut(rest, "/")
			if artifactrules.WellFormedToken(tok) {
				return prefix + "<capability>", true
			}
		}
	}
	if strings.HasPrefix(p, publicshare.PagePrefix) || strings.HasPrefix(p, publicshare.Prefix) {
		return publicshare.RedactPath(p), true
	}
	if rest, ok := strings.CutPrefix(p, federation.InstallScriptPath); ok {
		code, tail, _ := strings.Cut(rest, "/")
		if code != "" {
			if tail != "" {
				tail = (&url.URL{Path: "/" + tail}).EscapedPath()
			}
			return federation.InstallScriptPath + "<code>" + tail, true
		}
		return p, true
	}
	return p, false
}

func longLived(r *http.Request) bool {
	if r.Method == http.MethodConnect {
		return true
	}
	path := r.URL.Path
	return path == "/api/v1/ws" || path == link.Path || path == link.StreamPath || path == bus.Path ||
		strings.HasPrefix(path, "/api/v1/plugins/") || strings.HasPrefix(path, "/api/v1/extensions/") || strings.HasSuffix(path, "/connect") ||
		isAssistantSocket(r)
}

// requestID keeps a client's id if it is a short token (it lands in logs), else makes one.
func requestID(client string) string {
	if n := len(client); n >= 4 && n <= 32 && strings.Trim(client, "0123456789abcdefABCDEF-") == "" {
		return client
	}
	return randomHex(4)
}

func writeJSON(w http.ResponseWriter, v any) { apierr.WriteJSON(w, v) }

// marshalItems preserves literal HTML characters to keep transcript responses compact.
func marshalItems(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := itemsEncoder(&b).Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// writeItemsJSON is writeJSON for a body of transcript items (marshalItems).
func writeItemsJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = itemsEncoder(w).Encode(v)
}

func itemsEncoder(w io.Writer) *json.Encoder {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

var agentTypeRe = lazyre.New(`^[a-z][a-z0-9_-]{0,31}$`)

func (h *Hub) withMachine(fn func(http.ResponseWriter, *http.Request, *Machine)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := h.localMachine(r.PathValue("mid"))
		if m == nil {
			writeErr(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
			return
		}
		if m.conversationDeleted(r.PathValue("sid")) {
			writeErrCode(w, http.StatusGone, "conversation_deleted", i18n.Err("assistant-conversation_delete.deleted"))
			return
		}
		w = apierr.WithMachine(w, m.name())
		if sid := r.PathValue("sid"); sid != "" {
			w = conversationWriter(w, m, sid)
		}
		fn(w, r, m)
	}
}

func conversationWriter(w http.ResponseWriter, m *Machine, sid string) *conversationResponseWriter {
	return &conversationResponseWriter{ResponseWriter: w, machine: m, id: sid, header: w.Header().Clone()}
}

func callErr(w http.ResponseWriter, r *http.Request, err error) {
	if writeClientClosedRequest(w, r) {
		return
	}
	callErrNoRequest(w, err)
}

func writeClientClosedRequest(w http.ResponseWriter, r *http.Request) bool {
	// A 499 requires cancellation of the original request, even if a downstream operation was canceled.
	if r != nil && errors.Is(r.Context().Err(), context.Canceled) {
		w.WriteHeader(statusClientClosedRequest)
		return true
	}
	return false
}

func callErrNoRequest(w http.ResponseWriter, err error) {
	if errors.Is(err, errManagerOffline) { // the manager that carries the machine is not there (devices_link.go)
		body := apierr.CodeBody(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		apierr.AttachMachineUserMessage(w, body, "apierr-apierr.manager_offline_machine", "apierr-apierr.manager_offline")
		writeErrorBody(w, http.StatusServiceUnavailable, body)
		return
	}
	apierr.Call(w, err)
}

// statusClientClosedRequest is the de facto status (nginx's 499) for a request its client gave up on before the answer.
const statusClientClosedRequest = 499

// Kept for the archived-sessions handler, which shares the same error mapping.
var readCallErr = callErr

// callNode relays a raw JSON result and keeps each caller's timeout and error mapping.
func (h *Hub) callNode(w http.ResponseWriter, r *http.Request, m *Machine, method string, params any, timeout time.Duration, outdated string, args i18n.Args, handle ...func(error) bool) (json.RawMessage, bool) {
	w = apierr.WithMachine(w, m.name())
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if strings.HasPrefix(method, "git.") {
		var err error
		method, params, err = backendGitTarget(r, method, params)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return nil, false
		}
	}
	var out json.RawMessage
	if err := m.call(ctx, method, params, &out); err != nil {
		if h.nodeOutdated(w, r, err, outdated, args) {
			return nil, false
		}
		for _, f := range handle {
			if f(err) {
				return nil, false
			}
		}
		callErr(w, r, err)
		return nil, false
	}
	return out, true
}

func writeRawJSON(w http.ResponseWriter, out json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

// proxy forwards a GET to the machine's node and returns its result verbatim.
func (h *Hub) proxy(method string, params func(*http.Request) any) http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		var p any = map[string]any{}
		if params != nil {
			p = params(r)
		}
		out, ok := h.callNode(w, r, m, method, p, 30*time.Second, "", nil)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	})
}

func (h *Hub) formatHTTPItems(r *http.Request, rows []proto.Item) []proto.Item {
	lang := h.requestLang(r)
	return transcripttext.ClientItems(lang, h.requestDraws(r), transcripttext.Items(lang, h.toldTo(r).Items(h.withInjected(rows))))
}

// markSettledReplyPlaceholders asks the owning manager's feed for the recovery notice while no kept answer holds
// (transcripttext.Notices). The manager stays the source of recovery; the hub only changes the client projection.
func (h *Hub) markSettledReplyPlaceholders(ctx context.Context, m *Machine, sid string, rows []proto.Item) []proto.Item {
	if m == nil || sid == "" || len(rows) == 0 {
		return rows
	}
	row, listed := m.session(sid)
	if !listed || !m.isAssistant(row) {
		return rows
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return h.assistant.replyNotices.MarkPage(callCtx, m.cfg.ID, sid, rows, m.call, transcripttext.Caller(h.managerCaller(h.sessionOwner(m.cfg.ID, sid))))
}

// refreshSettledReplyProjection publishes only the changed item after the manager's missing-reply notice settles a
// placeholder. It runs only for an open subscriber and never sends or resumes a turn.
func (h *Hub) refreshSettledReplyProjection(sid string) {
	m, ok := h.assistantMachineForSession(sid)
	if !ok {
		return
	}
	key := [2]string{m.cfg.ID, sid}
	h.mu.Lock()
	subscribed := h.audienceLocked().subs[key] != nil
	h.mu.Unlock()
	if !subscribed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var raw json.RawMessage
	if err := m.call(ctx, "session.items", map[string]any{
		"session_id": sid, "turns": 1, "lazy_images": true,
	}, &raw); err != nil {
		return
	}
	owner := h.sessionOwner(m.cfg.ID, sid)
	out, ok := transcripttext.RefreshPage(ctx, m.cfg.ID, sid, raw, transcripttext.Caller(h.managerCaller(owner)))
	if !ok {
		return
	}
	m.onEvent("session.items", out)
}

// sessionItems serves lazy images only when requested.
func (h *Hub) sessionItems(w http.ResponseWriter, r *http.Request, m *Machine) {
	q, queryErr := url.ParseQuery(r.URL.RawQuery)
	if h.sessionNavigation(w, r, m, q, queryErr) {
		return
	}
	params := map[string]any{"session_id": r.PathValue("sid")}
	if q.Get("include_before_clear") == "1" {
		params["include_before_clear"] = true
	}
	strict := q.Get("strict") == "1"
	if strict {
		params["strict_read"] = true
	}
	userInputs := q.Get("user_inputs") == "1"
	if userInputs { // the index carries positions and bounded excerpts
		for _, key := range [...]string{"user_inputs", "meta_only", "highlights"} {
			if q.Get(key) == "1" {
				params[key] = true
			}
		}
	}
	// An omitted or empty paging parameter differs from sequence zero on older runtimes.
	for _, k := range []string{"before_seq", "limit", "turns"} {
		if userInputs && k == "before_seq" {
			continue // the public index spans the conversation independently of page cursors
		}
		if v := q.Get(k); v != "" {
			params[k] = atoi(v)
		}
	}
	sessioncache.ApplyItemsRPCParams(params, q)
	if classes := q.Get("fold_classes"); classes != "" {
		params["fold_classes"] = classes
	}
	if q.Has("through_seq") { // opening a fold: its lines, from_seq through through_seq
		params["from_seq"], params["through_seq"] = atoi(q.Get("from_seq")), atoi(q.Get("through_seq"))
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	defer h.enterForegroundRead(m)()
	sid := r.PathValue("sid")
	key, session := m.cacheSession(sid)
	if userInputs {
		index, err := sessioncache.ReadInputIndex(ctx, params, m.indexWarmUntil, m.call)
		if err != nil {
			callErr(w, r, err)
			return
		}
		if index.Inputs == nil || index.Total != len(index.Inputs) {
			writeErr(w, http.StatusBadGateway, errors.New("incomplete user input index"))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		telemetry.ItemsRead(r.Context(), "user_inputs", h.sessionCache.ObserveIndexHistory(key, session, index.History).String())
		writeJSON(w, index)
		return
	}
	cacheQuery := sessioncache.QueryFrom(q)
	res, cached := h.sessionCache.Answer(key, session, cacheQuery, !m.reachable())
	if !cached.Served() {
		// One remote read per page and read fence, shared by the requests asking for it meanwhile (sessioncache Read).
		var err error
		res, err = h.sessionCache.Read(ctx, key, session, cacheQuery, func(ctx context.Context) (sessioncache.Page, error) {
			return sessioncache.ReadItemsPage(ctx, params, m.indexWarmUntil, m.call)
		})
		if err != nil {
			callErr(w, r, err)
			return
		}
		if res.Stale() {
			cached = sessioncache.AnswerStale
		}
		if strict && !res.StrictRead() {
			writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("chatexport.node_version"))
			return
		}
	}
	if !strict && !res.Stale() {
		hasNewer := res.MoreAfter() || res.More() || atoi(q.Get("before_seq")) > 0 || atoi(q.Get("through_seq")) > 0
		h.noteInlineViewPage(m.cfg.ID, sid, res.Items(), res.History(), hasNewer)
	}
	latestPage := atoi(q.Get("before_seq")) == 0 && atoi(q.Get("through_seq")) == 0
	rows := res.Items()
	if latestPage {
		rows = h.markSettledReplyPlaceholders(r.Context(), m, r.PathValue("sid"), rows)
	}
	res.SetItems(h.formatHTTPItems(r, rows))
	// Allow binding a pending live Hub TTFT on latest-page / incremental reads while keeping historical pages read-only.
	allowBind := latestPage && principalOf(r.Context()).Role != roleReadOnly && !res.Stale()
	h.ttft.Annotate(m.cfg.ID, sid, res.Items(), allowBind)
	if q.Get("lazy_images") == "1" {
		res.SetItems(proto.WithoutImageData(res.Items()))
	}
	telemetry.ItemsRead(r.Context(), cacheQuery.Kind(), cached.String())
	writeItemsJSON(w, res)
}

// Pass only potential cards from the trusted node response, before compatibility rewrites for the client.
func (h *Hub) noteInlineViewPage(machine, sid string, items []proto.Item, history string, hasNewer bool) {
	settled := transcript.SettledTurnMask(items)
	var cards []proto.Item
	settledCount := 0
	allSettledSoFar := true
	for i, it := range items {
		if it.ID == "" || it.Role != "assistant" || it.Kind != proto.KindText || (it.FullSize == 0 && !wire.HasAssistantView(it.Text)) {
			continue
		}
		text := it.Text
		if it.FullSize > 0 {
			text = "" // the manager must read and validate the complete item
		}
		cards = append(cards, proto.Item{
			ID: it.ID, Seq: it.Seq, Role: it.Role, Kind: it.Kind, Text: text, TS: it.TS, FullSize: it.FullSize, RetiredSegment: it.RetiredSegment,
		})
		if allSettledSoFar && settled[i] {
			settledCount++
		} else {
			allSettledSoFar = false
		}
	}
	if len(cards) > 0 {
		h.asstOf(h.sessionOwner(machine, sid)).notify(assistantwire.EventInlineViewPage, assistantwire.SessionItems{
			MachineID: machine, SessionID: sid, Items: cards, History: history, SettledCount: settledCount, HasNewer: hasNewer,
		})
	}
}

func readSessionItem(w http.ResponseWriter, r *http.Request, m *Machine, method string, strict bool, out any) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	params := map[string]any{"session_id": r.PathValue("sid"), "item_id": r.PathValue("iid")}
	if strict {
		params["strict_read"] = true
	}
	if err := m.call(ctx, method, params, out); err != nil {
		callErr(w, r, err)
		return false
	}
	return true
}

func (h *Hub) sessionItemFull(w http.ResponseWriter, r *http.Request, m *Machine) {
	defer h.enterForegroundRead(m)()
	strict := r.URL.Query().Get("strict") == "1"
	var full struct {
		proto.Item
		StrictRead      bool `json:"strict_read,omitempty"`
		SourceTextBytes *int `json:"source_text_bytes,omitempty"`
	}
	if !readSessionItem(w, r, m, "session.item", strict, &full) {
		return
	}
	if strict && !full.StrictRead {
		writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("chatexport.node_version"))
		return
	}
	it := full.Item
	if !strict && principalOf(r.Context()).Role != roleReadOnly {
		// A client opened an item whole. Let the channels following its view see it too (fleet_follow.go).
		h.asstOf(h.sessionOwner(m.cfg.ID, r.PathValue("sid"))).notify(assistantwire.EventSessionItems, assistantwire.SessionItems{MachineID: m.cfg.ID, SessionID: r.PathValue("sid"),
			Items: []proto.Item{it}})
	}
	if it.RuntimePlaceholder && transcript.ReplyPlaceholder(it.Text) {
		if row, listed := m.session(r.PathValue("sid")); listed && m.isAssistant(row) {
			owner := h.sessionOwner(m.cfg.ID, r.PathValue("sid"))
			callCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			it = transcripttext.MarkItem(callCtx, m.cfg.ID, r.PathValue("sid"), it, m.call,
				transcripttext.Caller(h.managerCaller(owner)))
		}
	}
	// MarkItem reads the node's unlocalized page. Run the client projection once over the final item so a settled
	// Chinese notice is translated and compatibility rewriting still applies.
	full.Item = h.formatHTTPItems(r, []proto.Item{it})[0]
	writeItemsJSON(w, full)
}

// sessionImage serves an item's original or its explicitly requested preview as raw bytes.
func (h *Hub) sessionImage(w http.ResponseWriter, r *http.Request, m *Machine) {
	defer h.enterForegroundRead(m)()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	query := r.URL.Query()
	params := map[string]any{"session_id": r.PathValue("sid"), "item_id": r.PathValue("iid")}
	var preview int
	if query.Has("preview") {
		preview = atoi(query.Get("preview"))
		if preview <= 0 || preview > proto.ThumbMax {
			writeErr(w, http.StatusBadRequest, errors.New("invalid image preview size"))
			return
		}
		params["preview"] = preview
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var img proto.Image
	if err := m.call(ctx, "session.image", params, &img); err != nil {
		callErr(w, r, err)
		return
	}
	if preview != 0 && (img.Preview != preview || img.Version == "") {
		// An older peer ignored the preview request. Keep the original on its own URL.
		query.Del("preview")
		query.Del("v")
		w.Header().Set("Cache-Control", "private, no-store")
		u := *r.URL
		if signedURLOf(r.Context()) {
			query.Del(urlSignParam)
			u.RawQuery = query.Encode()
			signed, _, signErr := h.signURLForPrincipal(principalOf(ctx), requestClientOf(ctx), u.RequestURI(), time.Now().UTC())
			if signErr != nil {
				writeErr(w, http.StatusForbidden, signErr)
				return
			}
			http.Redirect(w, r, signed, http.StatusFound)
			return
		}
		u.RawQuery = query.Encode()
		http.Redirect(w, r, u.RequestURI(), http.StatusFound)
		return
	}
	data, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var contentType string
	cache := "private, max-age=31536000, immutable"
	var tag string
	if preview != 0 {
		var ok bool
		if contentType, ok = servemime.Thumb(img.Mime); !ok {
			writeErr(w, http.StatusBadGateway, errors.New("invalid image preview"))
			return
		}
		tag = fmt.Sprintf("%q", fmt.Sprintf("preview-%d-%s-%s", preview, img.Version, contentType))
		if query.Get("v") != img.Version {
			cache = "private, no-cache"
		}
	} else {
		contentType = servemime.SessionImage(img.Mime)
		if contentType == "image/svg+xml" {
			// Preserve inline <style> rendering inside <img> while forcing top-level navigation to download
			// (preventing zero-JS meta-refresh/referrer exfiltration of ?token= URLs).
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
			w.Header().Set("Content-Disposition", "attachment")
		} else if contentType == "application/octet-stream" {
			w.Header().Set("Content-Disposition", "attachment")
		}
		tag = fmt.Sprintf("%q", fmt.Sprintf("original-%s-%s", contentType, img.ContentVersion()))
	}
	if signedURLOf(r.Context()) {
		cache = signedNoStoreHeader
	}
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("ETag", tag)
	if tagMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(data)
}

func (h *Hub) sessionVisualization(w http.ResponseWriter, r *http.Request, m *Machine) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var html string
	if !readSessionItem(w, r, m, "session.visualization", false, &html) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment")
	vizCache := "private, max-age=31536000, immutable"
	if signedURLOf(r.Context()) {
		vizCache = signedNoStoreHeader
	}
	w.Header().Set("Cache-Control", vizCache)
	_, _ = w.Write([]byte(html))
}

// proxyBody forwards a POST body (plus session_id from the path) to the node.
func (h *Hub) proxyBody(method string) http.HandlerFunc {
	// Resuming an offline session can take a while (shell + claude startup).
	return h.proxyBodyFor(method, 90*time.Second)
}

// proxyBodyFor is proxyBody that waits up to timeout for the node.
func (h *Hub) proxyBodyFor(method string, timeout time.Duration, mutate ...func(*http.Request, map[string]any)) http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		p, ok := optionalObject(w, r, 32<<20)
		if !ok {
			return
		}
		p["session_id"] = r.PathValue("sid")
		for _, f := range mutate {
			f(r, p)
		}
		out, ok := h.callNode(w, r, m, method, p, timeout, "", nil)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	})
}

// interruptSession also retires pending follow-ups through the manager; this is the apps' Stop, so the node may answer first.
func (h *Hub) interruptSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	sid, received := r.PathValue("sid"), time.Now().UTC()
	p, ok := optionalObject(w, r, 32<<20)
	if !ok {
		return
	}
	clientop.InterruptParams(p, sid, received)
	r = h.captureHumanSubmission(r, "")
	out, ok := h.callNode(w, r, m, "session.interrupt", p, 90*time.Second, "", nil)
	if !ok {
		return
	}
	if _, ok := m.session(sid); ok {
		h.asstOf(h.sessionOwner(m.cfg.ID, sid)).UserStopped(r.Context(), assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: sid})
	}
	writeRawJSON(w, out)
}

func (h *Hub) listSessions(w http.ResponseWriter, r *http.Request) {
	named, ok := h.sessionsManager(w, r) // ?manager=<id>: that manager's computers only (sessions_list.go)
	if !ok {
		return
	}
	// Only include_inactive selects the historical window; cursor pagination stays on the indexed list.
	if history, err := historyMode(r); err != nil {
		sessionListErr(w, err)
		return
	} else if history {
		h.historySessions(w, r, named)
		return
	}
	_, lookup := r.URL.Query()["session_id"]
	if lookup || sessionlist.Enabled(r.URL.Query()) {
		h.pagedSessions(w, r, named)
		return
	}
	mid, em, p, told := r.URL.Query().Get("machine_id"), extensionManager(r), principalOf(r.Context()), h.toldTo(r)
	if em != "" && mid != "" && h.machineOwner(mid) != em {
		writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		return
	}
	scope := sessioncache.NewLegacyListScope(named, mid, em, p.Extension, h.requestLang(r), p.Role, h.spacesHidden(r), told != nil)
	var stack [8]sessioncache.LegacyMachineInput
	inputs := stack[:0]
	for _, m := range h.machinesNow() {
		if owner := h.machineOwner(m.cfg.ID); (mid == "" || m.cfg.ID == mid) && (em == "" || owner == em) && (named == "" || owner == named) {
			inputs = append(inputs, sessioncache.NewLegacyMachineInput(m.cfg.ID, owner, m.keptSessions(), h.deletedAt(m.cfg.ID), told.Of(m.cfg.ID)))
		}
	}
	h.listCache.Legacy().Serve(w, r, scope, inputs, gzipWanted(r))
}

type sessionStartRequest struct {
	Via json.RawMessage `json:"via,omitempty"` // HTTP provenance, consumed before forwarding or persisting the start.
	// Runtime and Channel are the requested execution dimensions; the manager resolves their legacy launcher.
	Runtime          string             `json:"runtime,omitempty"`
	Channel          string             `json:"channel,omitempty"`
	Tier             string             `json:"tier,omitempty"`
	Capability       string             `json:"capability,omitempty"`
	ModelAliases     proto.ModelAliases `json:"model_aliases,omitempty"`
	MachineID        string             `json:"machine_id"`
	Cwd              string             `json:"cwd"`
	Launcher         string             `json:"launcher"`
	AgentType        string             `json:"agent_type,omitempty"`
	WorkSession      bool               `json:"work_session,omitempty"`
	Model            string             `json:"model,omitempty"` // picked in "New agent" for this start; empty: applyModel's
	Prompt           string             `json:"prompt"`
	ClientMsgID      string             `json:"client_msg_id,omitempty"`
	Images           []proto.Image      `json:"images,omitempty"`
	ResumeSessionID  string             `json:"resume_session_id"`
	WorkspaceID      string             `json:"workspace_id"`
	DesktopProjectID string             `json:"desktop_project_id"`
	// Host selects the machine's enabled engine, defaulting to its configured host.
	Host           string                    `json:"host,omitempty"`
	PermissionMode string                    `json:"permission_mode,omitempty"`
	Effort         string                    `json:"effort,omitempty"`
	Orchestrator   *proto.OrchestratorConfig `json:"orchestrator,omitempty"`
	// LauncherDefaultEffort keeps an explicit launcher's effort at its native default.
	LauncherDefaultEffort bool   `json:"launcher_default_effort,omitempty"`
	Speed                 string `json:"speed,omitempty"`
	ServiceTier           string `json:"service_tier,omitempty"`
	Ultracode             *bool  `json:"ultracode,omitempty"`
	// Goal is applied after the first input. An unsupported goal must refuse the start.
	Goal    string `json:"goal,omitempty"`
	TabName string `json:"tab_name,omitempty"`
	// Async permits input before readiness. NameHint names sessions whose first input the app sends separately.
	Async    bool   `json:"async,omitempty"`
	NameHint string `json:"name_hint,omitempty"`
	TodoID   string `json:"todo_id,omitempty"`
	// Pool resolves the execution target and per-machine directory.
	Pool            string            `json:"pool,omitempty"`
	AllowedMachines []string          `json:"allowed_machines,omitempty"`
	MachineDirs     map[string]string `json:"machine_dirs,omitempty"`
	StickyMachine   string            `json:"sticky_machine,omitempty"`
	// Parent becomes an incoming parent link after the new session exists.
	Parent proto.EntityRef `json:"parent,omitempty"`
	// Links optionally attaches additional Core peer EntityLinks once the session starts.
	Links           []proto.EntityLinkInput `json:"links,omitempty"`
	IsSubagent      bool                    `json:"is_subagent,omitempty"`
	ParentSessionID string                  `json:"parent_session_id,omitempty"`
	ParentMachineID string                  `json:"parent_machine_id,omitempty"`
	SubagentOrigin  string                  `json:"subagent_origin,omitempty"`
	Origin          string                  `json:"origin,omitempty"`
	Purpose         string                  `json:"purpose,omitempty"`
}

func (h *Hub) startSession(w http.ResponseWriter, r *http.Request) {
	var input sessionStartRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, proto.MessageBodyLimit)) // a first message with its pictures
	if err == nil {
		err = json.Unmarshal(body, &input)
	}
	if err != nil {
		writeBodyErr(w, err, err)
		return
	}
	var via any
	_ = json.Unmarshal(input.Via, &via)
	input.Via = nil
	h.startSessionWith(w, r, input, false, viaMarked(via))
}

// Neither a generated handoff nor an indirect request counts as the owner's input.
func (h *Hub) startSessionWith(w http.ResponseWriter, r *http.Request, p sessionStartRequest, handoff, indirect bool) {
	if err := p.ModelAliases.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(p.ModelAliases) != 0 && p.ResumeSessionID != "" {
		writeErr(w, http.StatusBadRequest, errors.New("model_aliases require a new Claude Code session"))
		return
	}
	if err := p.Orchestrator.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	p.Orchestrator = p.Orchestrator.Normalized()
	if p.Orchestrator != nil && p.ResumeSessionID != "" {
		writeErr(w, http.StatusBadRequest, errors.New("orchestrator settings require a new Antigravity session"))
		return
	}
	orig := p
	replay := heldStartReplayOf(r.Context())
	if strings.HasPrefix(p.ClientMsgID, proto.A2ADeliveryPrefix) || strings.HasPrefix(p.ClientMsgID, proto.SegmentOnceIDPrefix) {
		writeErrCode(w, http.StatusBadRequest, "client_msg_id_reserved", i18n.Err("hub-send.reserved_id"))
		return
	}
	if p.WorkSession && (p.Launcher == "" || p.AgentType == "" || strings.TrimSpace(p.Cwd) == "" ||
		p.ResumeSessionID != "" || p.TodoID != "" || p.WorkspaceID != "" || p.Host != "") {
		writeErrCode(w, http.StatusBadRequest, "work_target_required", errors.New("Choose a computer, project folder, harness and launcher for the new session."))
		return
	}
	pr := principalOf(r.Context())
	startOrigin, startOriginRef, originStatus, err := assistantwire.ValidateSessionStartOrigin(pr.Role == roleExtension, pr.Extension, p.Origin, p.Purpose, p.ResumeSessionID != "")
	if err != nil {
		writeErr(w, originStatus, err)
		return
	}
	hasSubagent, subStatus, err := assistantwire.NormalizeSubagentStart(pr.Role == roleFull || pr.Role == roleExtension, p.ResumeSessionID != "", &p.IsSubagent, &p.ParentSessionID, &p.ParentMachineID, &p.SubagentOrigin, string(p.Parent))
	if err != nil {
		writeErr(w, subStatus, err)
		return
	}
	if hasSubagent {
		indirect = true
	}
	if apierr.ImagesOverLimit(w, proto.HubImageLimits.For(p.AgentType), len(p.Images)) {
		return
	}
	if !handoff && !hasSubagent && replay == nil {
		r = h.captureHumanSubmission(r, p.Prompt)
	}
	// Taken before the to-do handoff adds its own words and images: only the owner's own input counts.
	firstInput := p.ResumeSessionID == "" && (strings.TrimSpace(p.Prompt) != "" || len(p.Images) > 0)
	if p.TodoID != "" && principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return
	}
	// A start that attaches links changes the entity graph, which takes the role its own routes take (the manager's
	// todoWriter): a full device or an extension, never a scoped token that may only start agents.
	hasLinks := p.Parent != "" || len(p.Links) > 0
	if hasLinks {
		if role := principalOf(r.Context()).Role; role != roleFull && role != roleExtension {
			writeErr(w, http.StatusForbidden, errors.New("this role cannot attach entity links"))
			return
		}
	}
	requirePoolLauncher := false
	var poolOwner string
	var poolReservation assistantwire.ExecutionPoolReservationID
	defer func() { h.releaseExecutionPoolSlot(poolOwner, poolReservation, "", "") }()
	// Resolve an optional Execution Pool before machine lookup so callers can omit machine_id and let Core route.
	if poolName := strings.TrimSpace(p.Pool); poolName != "" && p.ResumeSessionID == "" {
		explicitMachine := strings.TrimSpace(p.MachineID)
		var allowed []string
		for _, m := range p.AllowedMachines {
			if m = strings.TrimSpace(m); m != "" {
				allowed = append(allowed, m)
			}
		}
		if explicitMachine != "" {
			if len(allowed) > 0 && !slices.Contains(allowed, explicitMachine) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("machine_id %q is not in allowed_machines", explicitMachine))
				return
			}
			allowed = []string{explicitMachine}
		}
		// The pool is the request's manager's, the one whose pools the caller listed: the same name on another manager
		// is another pool, on other computers.
		var ok bool
		poolOwner, ok = h.owner(w, r, h.byRequest)
		if !ok {
			return
		}
		if !h.requireStartCapability(w, r.Context(), poolOwner, assistantwire.CapabilityExecutionPools) {
			return
		}
		resolved, reservationID, rerr := h.reserveExecutionPool(r.Context(), poolOwner, proto.ExecutionPoolResolveRequest{
			Pool:            poolName,
			StickyMachine:   cmp.Or(strings.TrimSpace(p.StickyMachine), explicitMachine),
			AllowedMachines: allowed,
			MachineDirs:     p.MachineDirs,
			SpecOverride: proto.ExecutionSpec{
				Runtime: strings.TrimSpace(p.Runtime),
				Channel: strings.TrimSpace(p.Channel),
				Model:   strings.TrimSpace(p.Model),
				Effort:  strings.TrimSpace(p.Effort),
			},
		})
		poolReservation = reservationID
		if rerr != nil {
			var refused *startRefused
			if errors.As(rerr, &refused) {
				writeErr(w, http.StatusBadRequest, rerr)
				return
			}
			callErr(w, r, rerr)
			return
		}
		if resolved.Saturated {
			writeErrCode(w, http.StatusConflict, "pool_saturated", i18n.Err("assistant-execution.err_pool_saturated", i18n.Args{"pool": cmp.Or(resolved.PoolName, poolName)}))
			return
		}
		if resolved.Kind == proto.ExecutionPoolAPI {
			writeErr(w, http.StatusBadRequest, errors.New("direct API pool cannot start a machine session"))
			return
		}
		if resolved.Machine == "" || resolved.Verdict.Level == proto.CombinationBlocked {
			msg := "execution pool has no ready machine"
			if len(resolved.Verdict.Reasons) > 0 && resolved.Verdict.Reasons[0].Text != "" {
				msg = resolved.Verdict.Reasons[0].Text
			}
			writeErr(w, http.StatusBadRequest, errors.New(msg))
			return
		}
		if len(allowed) > 0 && !slices.Contains(allowed, resolved.Machine) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("execution pool resolved to %q outside the allowed machines", resolved.Machine))
			return
		}
		p.MachineID = resolved.Machine
		p.Cwd = cmp.Or(strings.TrimSpace(p.Cwd), resolved.ResolvedCwd)
		explicitLauncher := strings.TrimSpace(p.Launcher)
		explicitRuntime := strings.TrimSpace(p.Runtime)
		explicitChannel := strings.TrimSpace(p.Channel)
		requirePoolLauncher = explicitLauncher == "" && resolved.Launcher != ""
		p.Launcher = cmp.Or(explicitLauncher, resolved.Launcher)
		if explicitLauncher == "" || explicitRuntime != "" || explicitChannel != "" {
			p.Runtime = cmp.Or(explicitRuntime, resolved.Spec.Runtime)
			p.Channel = cmp.Or(explicitChannel, resolved.Spec.Channel)
		}
		p.Model = cmp.Or(strings.TrimSpace(p.Model), resolved.Spec.Model)
		p.Effort = cmp.Or(strings.TrimSpace(p.Effort), resolved.Spec.Effort)
		p.Speed = cmp.Or(strings.TrimSpace(p.Speed), resolved.Speed)
		p.PermissionMode = cmp.Or(strings.TrimSpace(p.PermissionMode), resolved.PermissionMode)
	}
	// An extension's token starts (or resumes) agents on its own manager's machines only (ownership.go).
	owner := h.sessionOwner(p.MachineID, p.ResumeSessionID)
	if _, err := h.extensionsOwn(r, owner); err != nil {
		writeErrCode(w, http.StatusForbidden, codeOtherManager, err)
		return
	}
	// Resuming with a permission mode changes that session's mode: an extension's token, only of a conversation its
	// extension opened (extension_modes.go).
	modeRestricted := pr.Role == roleScoped && !slices.Contains(pr.Scopes, extwire.ScopeAgentsPermissionMode)
	if modeRestricted && (p.PermissionMode != "" || p.ResumeSessionID != "") {
		scopedPermissionDenied(w, extwire.ScopeAgentsPermissionMode)
		return
	}
	m := h.localMachine(p.MachineID)
	if m == nil {
		writeErr(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return
	}
	if pr.Role == roleExtension && p.ResumeSessionID != "" && p.PermissionMode != "" {
		if why := h.extensionModeRefused(pr, p.MachineID, p.ResumeSessionID, map[string]any{"permission_mode": p.PermissionMode}); why != "" {
			h.refuseExtensionMode(w, r, pr, p.MachineID, p.ResumeSessionID, p.PermissionMode, why)
			return
		}
	}
	if restrictedAgentData(r) {
		// A scoped token resumes only a chat its computer lists, shown and outside any space. An extension's
		// resume is decided last (extensionResume): one its computer no longer lists goes to the computer's check (#10941).
		if pr.Role == roleScoped && p.ResumeSessionID != "" && !h.publicSessionForControl(m, p.ResumeSessionID) {
			writeErr(w, http.StatusNotFound, errDeleteUnknown)
			return
		}
		if identity.InSpace(startCwd(m, p.Cwd)) {
			writeErrCode(w, http.StatusForbidden, "permission_denied", i18n.Err("apierr-apierr.health_start_forbidden"))
			return
		}
	}
	if h.isRevokedID(m.cfg.ID) {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return
	}
	if h.machineUntrusted(m.cfg.ID) { // not confirmed yet (machine_trust.go)
		writeErrCode(w, http.StatusConflict, "machine_pending", i18n.Err("hub-machine_trust.start_pending"))
		return
	}
	if p.AgentType != "" && !agentTypeRe.MatchString(p.AgentType) {
		writeErr(w, http.StatusBadRequest, errors.New("unsupported agent type"))
		return
	}
	if p.ServiceTier != "" && !m.announces(nodeproto.SessionStartServiceTier) {
		writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("hub-machine.node_no_session_start_speed"))
		return
	}
	if len(p.ModelAliases) != 0 && !m.announces(nodeproto.SessionStartModelAliases) {
		writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("hub-machine.node_no_model_aliases"))
		return
	}
	if poolOwner != "" && owner != poolOwner && !h.requireStartCapability(w, r.Context(), owner, assistantwire.CapabilityExecutionPools) {
		return
	}
	if hasLinks && !h.requireStartCapability(w, r.Context(), owner, assistantwire.CapabilityEntityLinks) {
		return
	}
	opID := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Persona-Op-Id")))
	if replay != nil {
		opID = replay.opID
	}
	canHold := replay == nil && !handoff && p.ResumeSessionID == "" && opID != "" &&
		clientop.IsUUID(opID) && personSent(r.Context()) && h.requestWants(r, proto.FeatureAgentStartHold)
	if canHold && !m.isConnected() && h.tryHoldStart(r.Context(), w, r, m, orig, opID, true) {
		return
	}
	requestedAgent := cmp.Or(p.AgentType, configuredAgent(m, p.Launcher))
	p.TabName = strings.TrimSpace(p.TabName)
	nameFrom := p.Prompt
	if strings.TrimSpace(p.NameHint) != "" {
		nameFrom = p.NameHint
	}
	async := assistantwire.CanStartAsync(p.Async, p.ResumeSessionID, p.Launcher, requestedAgent)
	parent := r.Context()
	detached := r.Header.Get("X-Persona-Op-Id") != ""
	if detached {
		// Finish an accepted start even if its HTTP response is lost; client_ops records the outcome.
		parent = context.WithoutCancel(parent)
	}
	startErr := func(err error) {
		if detached {
			// The start ran on without its caller, and this answer is the receipt a retry with the same op id gets
			// back: it says what became of the start, never callErr's 499 for a caller that left (#19729).
			callErrNoRequest(w, err)
			return
		}
		callErr(w, r, err)
	}
	startedAt := time.Now()
	ctx, cancel := context.WithDeadline(parent, startedAt.Add(startBudgetForLauncher(async && !p.WorkSession, p.Launcher)))
	defer cancel()
	var res struct {
		Session      proto.Session `json:"session"`
		LauncherNote string        `json:"launcher_note,omitempty"` // a default it lacks gave way to another (#4661)
		// Instead: what an engine that runs only its own launchers ran in place of what was asked (#8140, the node's
		// answer passed on); launcher_note says it.
		Instead *proto.StartInstead `json:"instead,omitempty"`
		// LinksError reports a link failure after a successful start.
		LinksError string `json:"links_error,omitempty"`
	}
	raw, _ := json.Marshal(p)
	params := map[string]any{}
	_ = json.Unmarshal(raw, &params)
	// Strip Hub/Manager-only pool, link, origin, and visitor fields before forwarding session.start to the node.
	for _, key := range [...]string{"pool", "allowed_machines", "machine_dirs", "sticky_machine", "parent", "links", "origin", "purpose", "visitor"} {
		delete(params, key)
	}
	name := "" // a local placeholder now; the manager names the returned session in the background
	if p.TabName == "" && p.ResumeSessionID == "" && p.Launcher != claudeDesktopLauncher {
		name = nameFrom // Claude's desktop app has no tab: its manager names the session once the start has ended
	}
	// Resolve the agent parameters with the time remaining since the original start.
	if requirePoolLauncher {
		params["require_launcher"] = true
	}
	start := assistantwire.StartKey(randomHex(8)) // this start, to its manager: from its params to its end and to-do link
	note, results, err := h.agentStartParams(ctx, owner, m, p, params, name, start)
	delete(params, "tier")
	delete(params, "capability")
	cancel()
	if err != nil {
		var refused *startRefused
		if errors.As(err, &refused) {
			writeErr(w, 400, err)
			return
		}
		startErr(err) // 503 assistant_offline without the manager (the machine is its to reach), else 502
		return
	}
	// Account for the launcher the manager actually chose.
	resolvedLauncher, _ := params["launcher"].(string)
	if requirePoolLauncher && resolvedLauncher != p.Launcher {
		writeErrCode(w, http.StatusConflict, proto.CodeLauncherMissing, i18n.Err("apierr-apierr.launcher_missing", i18n.Args{"machine": m.name(), "launcher": p.Launcher}))
		return
	}
	resolvedAgent, _ := params["agent_type"].(string)
	if resolvedAgent != "" && !agentTypeRe.MatchString(resolvedAgent) {
		writeErr(w, http.StatusBadRequest, errors.New("unsupported agent type"))
		return
	}
	if mode, _ := params["permission_mode"].(string); modeRestricted && mode != "" {
		scopedPermissionDenied(w, extwire.ScopeAgentsPermissionMode)
		return
	}
	if resolvedAgent == "" && p.ResumeSessionID != "" {
		if c, ok := m.session(p.ResumeSessionID); ok {
			resolvedAgent = c.Agent
		}
	}
	if p.TodoID != "" {
		// The manager owns the handoff decision and any images it adds to the first input.
		hand := assistantwire.TodoHandoff{TodoID: p.TodoID, Text: p.Prompt, Agent: resolvedAgent}
		if p.ResumeSessionID == "" {
			hand.New, hand.MachineID, hand.Cwd = true, m.cfg.ID, startCwd(m, p.Cwd)
		}
		decided, handoffImages, ok := h.todoHandoff(r.Context(), w, hand)
		if !ok {
			return
		}
		p.Prompt = decided
		params["prompt"] = decided
		if strings.TrimSpace(decided) != "" {
			p.Images = append(p.Images, handoffImages...)
			mergeTodoImages(params, handoffImages)
		}
	}
	if handoff {
		if resolvedLauncher != p.Launcher {
			writeErr(w, http.StatusConflict, i18n.Err("hub-context_handoff.launcher_missing"))
			return
		}
		params["require_launcher"] = true
	}
	async, _ = params["async"].(bool)
	ctx, cancel = context.WithDeadline(parent, startedAt.Add(startBudgetForLauncher(async && !p.WorkSession, resolvedLauncher)))
	defer cancel()
	method := "session.start"
	if p.WorkSession {
		method = devicewire.MethodStartWorkSession // An old node must refuse, never silently ignore strict start options.
		if params["launcher"] != p.Launcher || (strings.TrimSpace(p.Model) != "" && params["model"] != strings.TrimSpace(p.Model)) {
			writeErrCode(w, http.StatusConflict, "work_target_changed", errors.New("The selected launcher or model changed."))
			return
		}
		if strings.TrimSpace(p.Model) == "" {
			// Launcher default leaves model and process fingerprints unspecified.
			delete(params, "model")
			delete(params, "model_fingerprint")
			delete(params, "proc_fingerprint")
		}
		if p.Effort == "" {
			delete(params, "effort")
		}
		setWorkLauncherConfig(m, p.Launcher, params)
	}
	// A delegated resume requires a public, known conversation on the target machine.
	checkedResume := false
	if pr.Role == roleExtension && p.ResumeSessionID != "" {
		var ok bool
		if checkedResume, ok = h.extensionResume(w, m, p.ResumeSessionID); !ok {
			return
		}
	}
	if checkedResume {
		params["resume_outside_health"] = true // nodeproto.ResumeOutsideHealth: set after the manager's fill, never the caller's
	}
	if p.ResumeSessionID == "" && opID != "" {
		params["op_id"] = opID // nodeproto.StartOpID: recorded by the node for reconnect reconciliation (#10674)
	}
	if h.machineOwner(m.cfg.ID) != owner {
		startErr(errManagerOffline)
		return
	}
	err = m.call(ctx, method, params, &res)
	model, _ := params["model"].(string)
	report := assistantwire.StartEnded{MachineID: m.cfg.ID, SessionID: p.ResumeSessionID, Launcher: resolvedLauncher, OK: err == nil, Start: start}
	if results != nil {
		report.Result = &assistantwire.AgentStartResult{
			ID: assistantwire.AgentStartResultID(randomHex(16)), SessionID: wireids.SessionID(res.Session.SessionID), Starting: res.Session.Starting, PickedModel: p.Model, PlannedModel: model, Launcher: res.Session.Launcher, Model: res.Session.Model, Instead: res.Instead,
		}
	}
	if replay != nil {
		replay.nodeCalled, replay.nodeErr = true, err
	}
	if err != nil {
		err = startplan.DirectoryRefusal(err, startCwd(m, p.Cwd))
		if canHold && errors.Is(err, errOffline) && h.tryHoldStart(ctx, w, r, m, orig, opID, false) {
			return
		}
		h.startEnded(owner, results, report, err)
		if re := (*rpc.Error)(nil); checkedResume && errors.As(err, &re) && re.Code == proto.CodeResumeUnknown {
			// Use the same hidden-session error when the node rejects the guarded resume.
			writeErr(w, http.StatusNotFound, errDeleteUnknown)
			return
		}
		startErr(apierr.OnMachine(err, m.name())) // a launcher the new tab cannot run "on <name>'s MacBook"
		return
	}
	if !async && p.ResumeSessionID == "" && res.Session.SessionID != "" && res.Session.SourceKind == proto.SourceClaudeDesktop {
		report.Started = &assistantwire.StartedSession{SessionID: assistantwire.AgentSessionID(res.Session.SessionID),
			Title: res.Session.Title, NameFrom: startplan.CutNameFrom(nameFrom)}
	}
	// Legacy managers expect the Hub to supply the final launcher and to
	// report a model separately, once the session is actually running.
	if results == nil && res.Instead != nil && res.Instead.Launcher != "" && res.Session.Launcher != "" {
		report.Launcher = res.Session.Launcher
	}
	if results != nil || !async {
		h.startEnded(owner, results, report, nil)
	}
	recordFirstInput := func() {
		// Before the machine lists it, the returned session says where it runs.
		started := res.Session
		started.Cwd = cmp.Or(started.Cwd, startCwd(m, p.Cwd))
		h.recordAcceptedProjectReviewInput(ctx, r, m.cfg.ID, started.SessionID, "first-agent:"+started.SessionID, &started, indirect)
	}
	if firstInput && p.TodoID == "" {
		// Record accepted input before the listing wait can be interrupted.
		recordFirstInput()
	}
	if results == nil && p.Model != "" && p.ResumeSessionID == "" && model == strings.TrimSpace(p.Model) &&
		(res.Instead == nil || res.Instead.Model == "") {
		if async {
			go h.modelUsedOnceStarted(owner, m.cfg.ID, res.Session.SessionID, report.Launcher, model)
		} else {
			h.modelUsed(owner, m.cfg.ID, report.Launcher, model)
		}
	}
	res.Session.MachineID = m.cfg.ID
	res.Session.Origin, res.Session.OriginRef, res.Session.OpenedBy = "", "", ""
	if res.Session.SessionID != "" && (pr.Role == roleExtension || pr.Role == roleScoped) {
		extRole := assistantwire.AgentExternalRoleExtension
		if pr.Role == roleScoped {
			extRole = assistantwire.AgentExternalRoleScoped
		}
		recCtx, recCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		recRes, recErr := callAssistant(recCtx, h.asstOf(owner), assistantwire.AgentExternalOriginMethod, assistantwire.AgentExternalOriginParams{
			MachineID: wireids.MachineID(m.cfg.ID), SessionID: wireids.SessionID(res.Session.SessionID), Role: extRole, Extension: wireids.ExtensionID(pr.Extension), Origin: startOrigin, OriginRef: startOriginRef, Create: p.ResumeSessionID == "", Resume: p.ResumeSessionID != "",
		})
		recCancel()
		if recErr != nil {
			h.logf("startSession: record external agent origin (%s/%s) for %s/%s: %v", pr.Role, pr.Extension, m.cfg.ID, res.Session.SessionID, recErr)
		} else {
			res.Session.Origin, res.Session.OriginRef, res.Session.OpenedBy = recRes.Origin, recRes.OriginRef, recRes.OpenedBy
		}
	}
	if hasSubagent && res.Session.SessionID != "" && res.Session.Status != proto.StatusBlocked {
		res.Session.IsSubagent = true
		if res.Session.ParentSessionID == "" && p.ParentSessionID != "" {
			res.Session.ParentSessionID = p.ParentSessionID
		}
		parentMachine := p.ParentMachineID
		if parentMachine == m.cfg.ID {
			parentMachine = ""
		}
		res.Session.SetSubagentProvenance(
			cmp.Or(res.Session.ParentMachineID(), parentMachine), res.Session.A2ATaskID(), cmp.Or(res.Session.SubagentOrigin(), p.SubagentOrigin),
		)
	}
	if hasLinks && res.Session.SessionID != "" {
		allLinks := make([]proto.EntityLinkInput, 0, len(p.Links)+1)
		if strings.TrimSpace(string(p.Parent)) != "" {
			allLinks = append(allLinks, proto.EntityLinkInput{
				Peer:      p.Parent,
				Direction: proto.EntityLinkFrom,
				Relation:  proto.EntityLinkParent,
			})
		}
		allLinks = append(allLinks, p.Links...)
		if err := h.attachSessionLinks(parent, owner, m.cfg.ID, res.Session.SessionID, allLinks); err != nil {
			res.LinksError = err.Error()
		}
	}
	namingSession := res.Session
	listed := false
	if shown, ok := h.awaitListed(ctx, m, res.Session.SessionID); ok {
		res.Session.State = shown.State // as the manager works it out (fleet_link.go)
		namingSession = shown
		listed = true
	}
	if p.TodoID != "" && p.ResumeSessionID == "" && strings.TrimSpace(p.Prompt) == "" && len(p.Images) == 0 {
		cwd := res.Session.Cwd
		if cwd == "" {
			cwd = startCwd(m, p.Cwd)
		}
		h.fresh.add(m.cfg.ID, res.Session.SessionID, p.TodoID, cwd) // its first message gets the background
	}
	if p.TodoID != "" {
		// The manager links it (a session without a title is named from its prompt) and says the todo's title.
		linked, err := h.asst().TodoLink(ctx, assistantwire.TodoLinkParams{TodoID: p.TodoID, MachineID: m.cfg.ID,
			SessionID: res.Session.SessionID, Title: res.Session.Title, Cwd: res.Session.Cwd, Agent: res.Session.Agent, Prompt: nameFrom,
			Started: p.ResumeSessionID == "", Start: start}) // a new session has no turn before its link (#34163)
		if err != nil {
			h.logf("startSession: link todo %s for %s/%s failed: %v", p.TodoID, m.cfg.ID, res.Session.SessionID, err)
		} else {
			res.Session.Todo = &proto.TodoRef{ID: p.TodoID, Title: linked.Title}
		}
		if firstInput {
			// After the link, so the manager finds the task when the relay delivers it.
			recordFirstInput()
		}
	}
	if firstInput && !handoff && !hasSubagent && replay == nil && personSent(r.Context()) && res.Session.SessionID != "" {
		// A first message that goes in with the start is the owner speaking, as one sent after the start is (send.go):
		// the manager takes it as the owner's activity in the session (last_user_msg_at among it, which keeps it in
		// Agents Highlights). Only a start the owner makes now: a held start played again when its computer is back may
		// come hours later, while they are away. The assistant's own starts come as device calls and never pass here.
		h.asstOf(h.sessionOwner(m.cfg.ID, res.Session.SessionID)).userSpoke(context.WithoutCancel(r.Context()),
			assistantwire.UserSpokeParams{
				SessionRef: assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: res.Session.SessionID},
				At:         time.Now().UTC(),
				Sender:     assistantwire.UserSpokeSenderPerson,
			})
	}
	if poolReservation != "" {
		if async && res.Session.SessionID != "" && res.Session.Starting && (!listed || namingSession.Starting) {
			go h.releasePoolSlotOnceSettled(poolOwner, m.cfg.ID, res.Session.SessionID, poolReservation)
		} else {
			h.releaseExecutionPoolSlot(poolOwner, poolReservation, m.cfg.ID, res.Session.SessionID)
		}
		poolReservation = ""
	}
	m.mu.Lock()
	engine := proto.EngineNames[cmp.Or(p.Host, startEngine(m.info))]
	m.mu.Unlock()
	res.LauncherNote = apierr.JoinNotes(h.requestLang(r), note, apierr.StartInstead(h.requestLang(r), engine, m.name(), res.Instead, res.Session))
	if !listed && res.Session.SessionID != "" {
		h.rememberRecentStart(m.cfg.ID, owner, res.Session)
	}
	res.Session = h.toldTo(r).Row(m.cfg.ID, res.Session)
	writeJSON(w, res)
	if p.TabName == "" && p.ResumeSessionID == "" && !desktopStartLauncher(resolvedLauncher) {
		requested, _ := params["tab_name"].(string)
		_ = h.notifyBus(h.machineOwner(m.cfg.ID), assistantwire.EventAgentTabNameStarted, assistantwire.AgentTabNameStart{
			MachineID: assistantwire.AgentMachineID(m.cfg.ID), SessionID: assistantwire.AgentSessionID(res.Session.SessionID),
			TabID:           assistantwire.AgentTabID(cmp.Or(namingSession.SlotID, namingSession.TabID)),
			ExpectedTabName: cmp.Or(namingSession.RenamableTabName(), requested), NameFrom: nameFrom,
		})
	}
}

// A negotiated report belongs to the connection that supplied the plan.
func (h *Hub) startEnded(owner string, results *busConn, report assistantwire.StartEnded, err error) {
	if !clientop.StartReport(&report, err) {
		return
	}
	if results != nil {
		_ = results.peer.Notify(assistantwire.EventStartEnded, report)
		return
	}
	h.asstOf(owner).notify(assistantwire.EventStartEnded, report)
}

func startEngine(info proto.NodeInfo) string {
	return info.EngineDefault()
}

func configuredAgent(m *Machine, launcher string) string {
	for _, l := range m.cfg.Launchers {
		if l.Name == launcher {
			return l.AgentType
		}
	}
	return ""
}

func startBudget(async bool) time.Duration {
	if async {
		return 15 * time.Second
	}
	return nodeproto.DirectStartSeconds * time.Second
}

// claudeDesktopLauncher is the node's launcher that starts a session in Claude's desktop app (node/claudedesktop_new.go).
const claudeDesktopLauncher = "claude-desktop"

func desktopStartLauncher(launcher string) bool {
	return launcher == claudeDesktopLauncher || launcher == "codex-app"
}

func startBudgetForLauncher(async bool, launcher string) time.Duration {
	if desktopStartLauncher(launcher) {
		return 3 * time.Minute // seed (30s), import (15s), and first message (up to 2m)
	}
	return startBudget(async)
}

// ---- WebSocket ----

type client struct {
	canonicalContracts atomic.Bool
	cancel             context.CancelFunc
	done               <-chan struct{} // the phone connection ended; pending writes become uncertain
	stopping           atomic.Bool
	readOnlyRejected   atomic.Bool
	dropped            atomic.Bool // closed for falling behind (dropSlow): the close runs once, not once per send that finds it full

	hub            *Hub
	conn           *websocket.Conn
	frameMu        sync.Mutex // held for each data frame writeWS writes (rejectClientHello: client_admission.go)
	out            chan []byte
	terminal       *socketflow.TerminalQueue
	bootstrap      *socketBootstrap
	mu             sync.Mutex
	meter          *socketTraffic
	traffic        trafficAttribution   // inferred once from the upgrade; hello may refine platform
	indexedSubs    map[[2]string]uint64 // subscription generation under Hub.mu
	subs           map[[2]string]bool
	subWG          sessioncache.BacklogWorkers
	termSubs       map[[3]string]bool       // canonical machine, session, requested machine; independent of stream retries
	fsw            map[[3]string]fsWatchReq // {machine id, cwd, asked id} -> the folders this browser has open there (fswatch.go)
	phone          bool
	phoneID        string
	phoneToolNames map[string]bool
	phonePhysical  bool
	relayChannels  map[string]*deviceRelayChannel
	activeAt       time.Time
	sim            bool // a simulator registered as phone: only used when no real iPhone is connected
	// runtimeCLI: the phone's DEBUG app offers its runtime CLI (runtime_cli.go); never one of the phone's tools.
	runtimeCLI bool
	// desktop: a desktop app (the Mac app, register_desktop); never the phone (desktops.go).
	desktop bool
	// device, role and kind: whose credential opened the connection (devicetokens.go); device is empty for the pairing token.
	device, role, kind string
	devicePrefs        devicePrefSocket
	scopes             []string
	expiresAt          time.Time
	uiConnection       string // hub-owned identity for targeted extension page transport
	terminalCommands   terminalQueue
	endingViews        map[string]chan struct{} // under Hub.fulls.mu until the end frame enters out
	fullViews          map[string]*fullRelay    // under Hub.fulls.mu
	uiWork             sync.WaitGroup
	uiRequests         chan struct{}
	uiRoute            chan uiStreamRequest // one dispatcher per app reader
	uiManagers         map[string]bool
	extTerm            *extterminal.Conn // the extension terminals it opened (hub/extterminal)
	extSocket          extsocket.State   // the extension socket projection state (hub/extterminal/extsocket)
	// pushDevice links the app registration to its paired credential.
	pushDevice string
	// delta clients retain the per-machine rows they last saw.
	delta    bool
	listMode bool // sessions_list: HTTP pages plus lightweight invalidations, never a full snapshot
	have     map[string]map[string][]byte
	// urlFeatures: what the app listed in the WebSocket URL's ?features= (wants).
	urlFeatures map[string]bool
	// clean: the app closed the connection itself (gone to the background), rather than the network dropping it.
	clean           bool
	lazy            bool // asked for items without image data (subscribe with lazy_images)
	fold            bool // asked for backlogs with the agent's work folded (subscribe with fold_work)
	name            string
	since           time.Time
	meta            clientMeta            // what it said about itself in client_hello (clientmeta.go)
	told            taskcaps.ToldFeatures // of the features: its hello, then pushFeatures
	acceptLang      i18n.Lang             // its upgrade request's Accept-Language (locale.go)
	deviceSessionID int64                 // immutable after registration in Hub.clients
}

// sendJSON queues a frame without blocking on slow clients.
func (c *client) sendJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.queue(b)
}

func (h *Hub) broadcast(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var typ string
	var ix proto.Interaction
	var carries bool
	switch e := v.(type) {
	case proto.ConversationDeletedEvent:
		key := [2]string{string(e.MachineID), string(e.SessionID)}
		h.mu.Lock()
		if group := h.bus.audience.subs[key]; group != nil {
			for c := range group.clients {
				h.bus.audience.unsubscribe(c, key)
			}
		}
		h.mu.Unlock()
		typ = string(e.HubEventType())
	case proto.HubEvent:
		typ = string(e.HubEventType())
		if withCard, ok := e.(interface{ HubEventInteraction() proto.Interaction }); ok {
			ix, carries = withCard.HubEventInteraction(), true
		}
	case map[string]any:
		typ, _ = e["type"].(string)
		ix, carries = e["interaction"].(proto.Interaction)
	}
	var elicitation, approvalMirror bool
	if carries {
		elicitation = ix.Kind == proto.IxElicitation
		approvalMirror = ix.MirrorOf != ""
	}
	h.broadcastToApprovalMirror(typ, b, elicitation, approvalMirror)
}

// broadcastRaw sends every app the message b (of type typ).
func (h *Hub) broadcastRaw(typ string, b []byte) { h.broadcastToApprovalMirror(typ, b, false, false) }

func (h *Hub) broadcastToApprovalMirror(typ string, b []byte, elicitation, approvalMirror bool) {
	switch typ {
	case string(proto.HubUpdateEventType):
		var envelope updateBroadcastEnvelope
		if json.Unmarshal(b, &envelope) != nil {
			return
		}
		var err error
		b, err = redactUpdateEnvelope(envelope, h.userLang())
		if err != nil {
			return
		}
	case "sessions", "interaction", "interaction_resolved": // what the Fleet activity is made of
		h.live.changed()
	}
	// Hold broadcast order through fan-out and select recipients atomically with replay registration.
	h.bus.audience.broadcast.Lock()
	defer h.bus.audience.broadcast.Unlock()
	h.mu.Lock()
	b, accepted := h.replay.Append(typ, b, elicitation, approvalMirror, time.Now(), randomHex)
	if !accepted {
		h.mu.Unlock()
		return
	}
	targets := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	localize := i18n.ExtensionEvent
	if typ == "machines" {
		localize = localizedMachineEvent
	}
	forms, legacy := map[i18n.Lang][]byte{}, map[i18n.Lang][]byte{}
	for _, c := range targets {
		c.mu.Lock()
		features := c.meta.features
		if (c.role != roleScoped || typ == "sessions") && (!elicitation || features["elicitation"]) &&
			(!approvalMirror || features[featureApprovalMirrors] || c.urlFeatures[featureApprovalMirrors]) &&
			(typ != legacyLarkEvent || !features[featureLarkViaMessaging]) {
			l := c.frameLangLocked()
			frame := localizedOnce(forms, l, b, localize)
			if !c.canonical() {
				if legacy[l] == nil {
					legacy[l] = compat.ProjectJSON(frame, false)
				}
				frame = legacy[l]
			}
			c.queueProjected(frame)
		}
		c.mu.Unlock()
	}
}

// Resolve the language under the same metadata lock as projection and queue admission.
func (c *client) frameLangLocked() i18n.Lang {
	if l := i18n.Lang(c.meta.Locale); i18n.Valid(l) {
		return l
	}
	if i18n.Valid(c.acceptLang) {
		return c.acceptLang
	}
	if c.hub != nil {
		return c.hub.userLang()
	}
	return i18n.Default
}

const legacyLarkEvent = "lark"

// featureLarkViaMessaging suppresses duplicate legacy notices after client negotiation.
const featureLarkViaMessaging = "lark_via_messaging"

// Hub.mu guards the indexes. The client's subscription map owns tombstones.
type socketAudience struct {
	broadcast  sync.Mutex
	subs       map[[2]string]*sessionSubscribers
	ui         map[string]*client
	known      int
	nextSub    uint64
	nextScreen atomic.Uint64
}

type sessionSubscribers struct {
	order      sync.Mutex // batches for this session are encoded and queued in order
	clients    map[*client]struct{}
	lastScreen uint64 // last screen admitted under order
}

// lockSubscribers returns with session order and Hub.mu held for the same index generation.
func (h *Hub) lockSubscribers(key [2]string) *sessionSubscribers {
	h.mu.Lock()
	for {
		g := h.audienceLocked().subs[key]
		if g == nil {
			h.mu.Unlock()
			return nil
		}
		if g.order.TryLock() {
			return g
		}
		h.mu.Unlock()
		g.order.Lock()
		h.mu.Lock()
		if h.bus.audience.subs[key] == g {
			return g
		}
		g.order.Unlock()
	}
}

func (a *socketAudience) subscribe(c *client, key [2]string) {
	if a.subs[key] == nil {
		a.subs[key] = &sessionSubscribers{clients: make(map[*client]struct{})}
	}
	a.subs[key].clients[c] = struct{}{}
	if c.indexedSubs[key] == 0 {
		a.nextSub++
		putEntry(&c.indexedSubs, key, a.nextSub)
	}
}

func (a *socketAudience) unsubscribe(c *client, key [2]string) {
	delete(c.indexedSubs, key)
	g := a.subs[key]
	if g == nil {
		return
	}
	delete(g.clients, c)
	if len(g.clients) == 0 {
		delete(a.subs, key)
	}
}

func (a *socketAudience) add(c *client) {
	if c.uiConnection != "" {
		a.ui[c.uiConnection] = c
	}
	c.mu.Lock()
	for k := range c.subs {
		a.subscribe(c, k)
	}
	c.mu.Unlock()
	a.known++
}

func (h *Hub) audienceLocked() *socketAudience {
	a := &h.bus.audience
	if a.subs == nil {
		a.subs = make(map[[2]string]*sessionSubscribers)
		a.ui = make(map[string]*client)
	}
	if a.known != len(h.clients) {
		// Reconcile direct registry changes without replacing an in-flight
		// publisher's session-order lock for a continuing subscriber.
		for key, group := range a.subs {
			for c := range group.clients {
				c.mu.Lock()
				_, live := h.clients[c]
				if !live || !c.subs[key] {
					a.unsubscribe(c, key)
				}
				c.mu.Unlock()
			}
		}
		clear(a.ui)
		a.known = 0
		for c := range h.clients {
			a.add(c)
		}
	}
	return a
}

func (h *Hub) forgetAudienceLocked(c *client) {
	a := &h.bus.audience
	for k := range c.indexedSubs {
		a.unsubscribe(c, k)
	}
	if a.ui[c.uiConnection] == c {
		delete(a.ui, c.uiConnection)
	}
	a.known = len(h.clients)
}

func (h *Hub) toSubscribers(machineID, sessionID string, v any) {
	h.toSubscribersWith(machineID, sessionID, "", v)
}

// toSubscribersWith builds a frame only when a subscribed client wants the feature.
func (h *Hub) toSubscribersWith(machineID, sessionID, feature string, v any) {
	if h.conversationDeleted(machineID, sessionID) {
		return
	}
	key := [2]string{machineID, sessionID}
	var screen uint64
	if _, ok := v.(screenPush); ok {
		screen = h.bus.audience.nextScreen.Add(1)
	}
	g := h.lockSubscribers(key)
	if g == nil {
		return
	}
	defer g.order.Unlock()
	// A blocked publisher can retry on a replacement watch whose first
	// screen has already arrived. Keep that watch's most recent screen.
	if screen != 0 && screen < g.lastScreen {
		h.mu.Unlock()
		return
	}
	type recipient struct {
		client     *client
		generation uint64
	}
	var first [1]recipient
	targets := first[:0]
	needsLegacy := false
	for c := range g.clients {
		if h.subscribedLocked(c, key, feature) {
			legacy := !c.canonical()
			targets = append(targets, recipient{c, c.indexedSubs[key]})
			needsLegacy = needsLegacy || legacy
		}
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var projected []byte
	if needsLegacy {
		projected = compat.ProjectJSON(b, false)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// The node remembers a delta before publishing it. A disconnect may have
	// cleared that text even before this publisher obtained the session lock.
	if d, ok := v.(deltaPush); ok && h.deltas != nil && (d.Text != h.deltas[key] || d.ItemID != h.deltaItems[key]) {
		return
	}
	for _, to := range targets {
		c := to.client
		if c.indexedSubs[key] != to.generation {
			continue
		}
		c.mu.Lock()
		if _, live := h.clients[c]; live && c.subs[key] && (feature == "" || c.urlFeatures[feature] || c.meta.features[feature]) {
			frame := b
			if !c.canonical() {
				if projected == nil {
					projected = compat.ProjectJSON(b, false)
				}
				frame = projected
			}
			if c.queueProjected(frame) && screen != 0 {
				g.lastScreen = screen
			}
		}
		c.mu.Unlock()
	}
}

func (h *Hub) subscribedLocked(c *client, key [2]string, feature string) bool {
	c.mu.Lock()
	sub := c.subs[key]
	c.mu.Unlock()
	if !sub {
		h.bus.audience.unsubscribe(c, key)
		return false
	}
	_, live := h.clients[c]
	return live && (feature == "" || c.wants(feature))
}

// Retained-state publication and replay must share a critical section.
func (h *Hub) toSubscribersLocked(machineID, sessionID, feature string, v any) {
	key := [2]string{machineID, sessionID}
	g := h.audienceLocked().subs[key]
	if g == nil {
		return
	}
	var b, legacy []byte
	for c := range g.clients {
		if !h.subscribedLocked(c, key, feature) {
			continue
		}
		if b == nil {
			var err error
			b, err = json.Marshal(v)
			if err != nil {
				return
			}
		}
		frame := b
		if !c.canonical() {
			if legacy == nil {
				legacy = compat.ProjectJSON(b, false)
			}
			frame = legacy
		}
		c.queueProjected(frame)
	}
}

// Sorted fields preserve legacy frame bytes without map allocation.
type (
	deltaPush struct {
		ItemID    string `json:"item_id,omitempty"`
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		Type      string `json:"type"` // "delta"
	}
	screenPush struct {
		MachineID string    `json:"machine_id"`
		SessionID string    `json:"session_id"`
		Status    string    `json:"status"`
		Text      string    `json:"text"`
		TS        time.Time `json:"ts"`
		Type      string    `json:"type"` // "screen"
	}
	livePush struct {
		Live      *proto.SessionLive `json:"live"`
		MachineID string             `json:"machine_id"`
		SessionID string             `json:"session_id"`
		Type      string             `json:"type"` // "live"
	}
)

// itemsToSubscribers builds each language and feature variant once per batch.
func (h *Hub) itemsToSubscribers(machineID, sessionID string, items []proto.Item, span itemSpan, moreAfter, batchMore bool) {
	if h.conversationDeleted(machineID, sessionID) {
		return
	}
	if items == nil {
		items = []proto.Item{}
	}
	loggedDowngrade := false
	buildFrames := func(items []proto.Item) [][]byte {
		frames, downgraded, _ := marshalItemsFramesWithLimits(itemsFrameOpts{
			machineID: machineID,
			sessionID: sessionID,
			items:     items,
			span:      span,
			moreAfter: moreAfter,
			batchMore: batchMore,
		}, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
		if downgraded && !loggedDowngrade && h.logger != nil {
			loggedDowngrade = true
			to := 0
			if span.ToSeq != nil {
				to = *span.ToSeq
			}
			h.logf("warn: downgraded oversized rewrite items broadcast machine_id=%q session_id=%q items=%d to_seq=%d", machineID, sessionID, len(items), to)
		}
		return frames
	}
	// One message per language and image mode: the node's Chinese lines read in each connection's (transcript_text.go).
	type form struct {
		lang  i18n.Lang
		lazy  bool
		draws transcripttext.Draws
	}
	// Serialize item batches while their frames are built outside the registry lock.
	key := [2]string{machineID, sessionID}
	g := h.lockSubscribers(key)
	if g == nil {
		return
	}
	defer g.order.Unlock()
	type variant struct {
		form
		canonical bool
	}
	variantLocked := func(c *client) variant {
		draws := transcripttext.DrawsOf(c.meta.Platform, func(f string) bool { return c.meta.features[f] })
		return variant{form{lang: c.frameLangLocked(), lazy: c.lazy, draws: draws}, c.canonical()}
	}
	type target struct {
		client     *client
		generation uint64
		variant    variant
	}
	targets := make([]target, 0, len(g.clients))
	for c := range g.clients {
		c.mu.Lock()
		if c.subs[key] {
			targets = append(targets, target{c, c.indexedSubs[key], variantLocked(c)})
		} else {
			h.bus.audience.unsubscribe(c, key)
		}
		c.mu.Unlock()
	}
	h.mu.Unlock()
	msgs := make(map[form][][]byte)
	legacy := make(map[form][][]byte)
	framesFor := func(v variant) [][]byte {
		frames, ok := msgs[v.form]
		if !ok {
			its := transcripttext.ClientItems(v.lang, v.draws, transcripttext.Items(v.lang, items))
			if v.lazy {
				its = proto.WithoutImageData(its)
			}
			frames = buildFrames(its)
			msgs[v.form] = frames
		}
		if v.canonical {
			return frames
		}
		if _, ok := legacy[v.form]; !ok {
			projected := slices.Clone(frames)
			for i, b := range frames {
				projected[i] = compat.ProjectJSON(b, false)
			}
			legacy[v.form] = projected
		}
		return legacy[v.form]
	}
	for _, to := range targets {
		c, v := to.client, to.variant
		for {
			frames := framesFor(v)
			h.mu.Lock()
			c.mu.Lock()
			current := variantLocked(c)
			subscribed := c.subs[key] && c.indexedSubs[key] == to.generation
			if subscribed && current == v {
				for _, b := range frames {
					if !c.queueProjected(b) {
						break
					}
				}
			}
			c.mu.Unlock()
			h.mu.Unlock()
			if !subscribed || current == v {
				break
			}
			v = current
		}
	}
}

// phoneClient prefers the eligible primary device, then real devices by recent activity.
func (h *Hub) phoneClient(tool ...string) *client {
	name := ""
	if len(tool) > 0 {
		name = tool[0]
	}
	hints := h.phoneDeviceHints()
	h.mu.Lock()
	defer h.mu.Unlock()
	if primary, offers := h.primaryPhoneLocked(name, hints); offers {
		if c := h.phoneClientLocked(name, primary, hints); c != nil {
			return c
		}
	}
	return h.phoneClientLocked(name, "", hints)
}

func (h *Hub) socketUnavailableLocked(c *client) bool {
	return h.wsStopping || h.stopping.Load() || h.quiesce.switching.Load() || h.devtok.devices.Revoked(c.device) || c.role == roleReadOnly && !h.readOnlyPrincipalAllowed(c.kind)
}

func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request) {
	if !h.enterWS() {
		http.Error(w, "hub stopping", http.StatusServiceUnavailable)
		return
	}
	defer h.wsHandlers.Done()
	upgrade := &wsUpgrade{ResponseWriter: w}
	// Independent deflate per message (RFC 7692) shrinks JSON broadcasts like sessions and task_plan
	// without keeping per-socket compression windows in memory; clients that do not advertise it fall back to plain frames.
	conn, err := websocket.Accept(upgrade, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       []string{wsAuthSubprotocol},
		CompressionMode:    websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	who := principalOf(r.Context())
	if who.Role == roleReadOnly && (!h.readOnlyPrincipalAllowed(who.Kind) || who.ExpiresAt.IsZero() || !time.Now().Before(who.ExpiresAt)) {
		cancel()
		_ = conn.Close(wsCloseReadOnlyExpired, "read-only session expired")
		return
	}
	if !who.ExpiresAt.IsZero() {
		expCtx, expCancel := expiringContext(ctx, who.ExpiresAt)
		defer expCancel()
		go func() {
			<-expCtx.Done()
			if ctx.Err() == nil {
				_ = conn.Close(wsCloseReadOnlyExpired, "session expired")
				cancel()
			}
		}()
	}
	c := &client{cancel: cancel, done: ctx.Done(), hub: h, conn: conn, subs: map[[2]string]bool{}, since: time.Now(),
		device: who.ID, role: who.Role, kind: who.Kind, scopes: slices.Clone(who.Scopes), expiresAt: who.ExpiresAt,
		delta:    who.Role != roleScoped && who.Role != roleReadOnly && who.Role != roleExtension && wantsFeature(r, featureSessionsDelta),
		listMode: who.Role != roleScoped && who.Role != roleExtension && wantsFeature(r, featureSessionsList), have: map[string]map[string][]byte{},
		urlFeatures: urlFeatures(r), acceptLang: i18n.FromRequest(r), meta: requestClientOf(r.Context()).socketMeta(ctx.Done())}
	c.extSocket = extsocket.New(who.Manager, c.scopes, who.Role == roleExtension && h.spacesHidden(r), h.machineOwner,
		h.extensionSessionSpace, c.socketSubscribed, h.toldTo(r).Socket())
	c.devicePrefs.target.Name = clip(who.Name, 80)
	appCtx := ctx
	if c.role == roleReadOnly {
		// A 4001 handshake owns the transport until its close frame goes out.
		// Cancel subscriptions and other application work as soon as access ends.
		var stopWork context.CancelFunc
		appCtx, stopWork = context.WithCancel(ctx)
		defer stopWork()
		c.done, c.meta.done = appCtx.Done(), appCtx.Done()
		c.cancel = func() {
			stopWork()
			if !c.readOnlyRejected.Load() {
				cancel()
			}
		}
	}
	c.out = make(chan []byte, 512)
	c.terminal = socketflow.NewTerminalQueue(socketflow.DefaultTerminalFrames, socketflow.DefaultTerminalBytes, &h.traffic.flow)
	c.bootstrap = socketflow.NewBootstrap(nil)
	c.traffic = h.requestTrafficAttribution(r, who)
	c.startSocketTraffic(strings.Contains(upgrade.Header().Get("Sec-WebSocket-Extensions"), "permessage-deflate"))
	c.uiConnection = randomHex(24)
	c.uiRequests = make(chan struct{}, 8)
	c.uiManagers = map[string]bool{}
	c.extTerm = extterminal.NewConn()
	if c.listMode {
		h.sessionListIndex() // before registration: never seed the index under h.mu
	}
	h.mu.Lock()
	if h.socketUnavailableLocked(c) {
		h.mu.Unlock()
		cancel()
		if c.role == roleReadOnly {
			_ = conn.Close(wsCloseReadOnlyExpired, "read-only session unavailable")
		} else {
			_ = conn.CloseNow()
		}
		return
	}
	putEntry(&h.wsConnections, c, struct{}{})
	h.mu.Unlock()
	var session *deviceSessionConnection
	var writerDone chan struct{}
	defer func() {
		cancel()
		_ = conn.CloseNow()
		if writerDone != nil {
			<-writerDone
		}
		c.rotateSocketTraffic(time.Now(), true)
		session.disconnected(err)
		h.dropClient(c)
		c.mu.Lock()
		subs := c.subs
		c.subs = map[[2]string]bool{}
		c.mu.Unlock()
		for k := range subs {
			if m := h.localMachine(k[0]); m != nil {
				// Each unwatch on its own: one node slow to answer holds up neither the others nor what follows here.
				m.watcherLeft(k[1])
				go m.syncUnwatch(k[1])
			}
		}
		h.terminalDrop(c)
		h.fullDrop(c)
		if c.terminal != nil {
			c.terminal.Close()
		}
		h.uiConnectionGone(c)
		for _, manager := range c.extTerm.Managers() {
			_ = h.notifyBus(manager, extwire.EventExtTerminalConnectionGone, h.uiPrincipal(c))
		}
		c.subWG.Wait()
	}()

	// Track registration too: shutdown must not miss a newly hijacked connection.
	session = h.deviceSessionConnected(r.WithContext(ctx), c)
	if session != nil {
		// Normal client cancellation is not a hub shutdown.
		session.ctx = r.Context()
		c.deviceSessionID = session.id
	}
	if !h.registerAndReplay(r, c, h.helloFor(who)) {
		if c.role == roleReadOnly {
			_ = conn.Close(wsCloseReadOnlyExpired, "read-only session unavailable")
		}
		return
	}
	if c.role != roleReadOnly {
		go h.fleetClientsChanged() // an app that takes elicitations (fleet_link.go)
	}

	writerDone = make(chan struct{})
	go func() {
		defer close(writerDone)
		defer c.cancel()
		session.writerStopped(c.writeWS(ctx, conn, func(hb heartbeatConfig) {
			session.heartbeat(hb)
			if err := setHeartbeatKeepAlive(upgrade.conn, hb); err != nil {
				h.logf("websocket keepalive: %v", err)
			}
		}))
	}()

	c.sendJSON(proto.NewMachinesEvent(localizedMachines(c.lang(), h.machineList())))
	if wantsCounts(c) {
		h.mu.Lock()
		for _, frame := range h.countsMessages() {
			c.queue(frame)
		}
		h.mu.Unlock()
	}
	if c.listMode {
		h.sessionListNotice(c)
	} else {
		for _, m := range h.machinesNow() {
			h.snapshotSessions(c, m)
		}
	}
	h.sendPendingInteractions(c, false)
	h.sendDesktops(c)
	c.bootstrap.Publish(c.out, true)

	for {
		_, data, readErr := conn.Read(ctx)
		if readErr != nil {
			err = readErr
			s := websocket.CloseStatus(readErr)
			c.clean = s == websocket.StatusNormalClosure || s == websocket.StatusGoingAway
			return
		}
		if c.meter != nil {
			c.meter.read.add(int64(len(data)))
		}
		if !h.dispatchClientFrame(appCtx, c, data) {
			_ = conn.Close(websocket.StatusGoingAway, "hub restarting")
			return
		}
	}
}

func (h *Hub) dispatchClientFrame(ctx context.Context, client *client, data []byte) bool {
	if h.quiesce.begin() {
		defer h.quiesce.end()
		ctx = withQuiesceHeld(ctx)
	}
	if h.stopping.Load() || h.quiesce.switching.Load() {
		return false
	}
	h.onClientMessage(ctx, client, data)
	return true
}

func (h *Hub) onClientMessage(ctx context.Context, c *client, data []byte) {
	var msg struct {
		Type          string          `json:"type"`
		MachineID     string          `json:"machine_id"`
		SessionID     string          `json:"session_id"`
		InteractionID string          `json:"interaction_id"`
		DeliveryID    string          `json:"delivery_id"`
		SinceSeq      int             `json:"since_seq"`
		LazyImages    bool            `json:"lazy_images"`
		FoldWork      bool            `json:"fold_work"`
		DeviceName    string          `json:"device_name"`
		DeviceID      string          `json:"device_id"` // register_phone / register_desktop: the app's id for pushes
		Platform      string          `json:"platform"`
		Simulator     *bool           `json:"simulator"`
		Tools         []proto.Tool    `json:"tools"`
		CallID        string          `json:"call_id"`
		Content       []proto.Content `json:"content"`
		IsError       bool            `json:"is_error"`
		Epoch         string          `json:"epoch"`
		AfterSeq      int             `json:"after_seq"`
		Manual        bool            `json:"manual"` // seen: the user pressed Mark as read (#7356)
		ObservedAt    time.Time       `json:"observed_at,omitzero"`

		RequestID      string `json:"request_id"`
		LocalMachineID string `json:"local_machine_id"`
		Nonce          string `json:"nonce"`

		// terminal_subscribe, terminal_input: the grid the app drives the terminal at (docs/integrations/terminal.md)
		Control  *termCtl                `json:"control"`
		Takeover bool                    `json:"takeover"`
		Fit      bool                    `json:"fit"`
		Pace     devicewire.TerminalPace `json:"pace"`
		Text     string                  `json:"text"`
		Scroll   int                     `json:"scroll"`
		At       []int                   `json:"at"`
		// terminal_input: a tap on a terminal the app drives, at a cell of its screen ([column, row], 0-based)
		Click []int `json:"click"`
		// fs_watch: the folders of machine_id this browser has open, and whether it shows cwd's Git status (fswatch.go)
		Cwd   string   `json:"cwd"`
		Paths []string `json:"paths"`
		Git   bool     `json:"git"`
		// herdr_open, herdr_input, herdr_resize, herdr_ack, herdr_focus: the web's full herdr view (herdrclient.go)
		ID    string `json:"id"`
		Data  string `json:"data"`
		B64   string `json:"b64"`
		Cols  int    `json:"cols"`
		Rows  int    `json:"rows"`
		Bytes int64  `json:"bytes"`
		Focus bool   `json:"focus"`
		// terminal_input: one mouse event on a terminal the app drives (feature terminal_mouse, docs/integrations/terminal.md "Mouse")
		Mouse *termMouse `json:"mouse"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	if c.role == roleScoped && !httpauth.ScopedSocketCommand(msg.Type) || c.role == roleExtension && !extsocket.Command(msg.Type) {
		return
	}
	if c.role == roleReadOnly && (h.rejectDisabledReadOnly(c) || !httpauth.ReadOnlySocketCommand(msg.Type)) {
		return
	}
	h.mu.Lock()
	c.activeAt = time.Now()
	h.mu.Unlock()
	switch msg.Type {
	case string(devicewire.DevicePrefFrameDevicePrefReady):
		c.readyDevicePrefs(data)
	case string(devicewire.DevicePrefFrameDevicePrefReceipt):
		c.receiveDevicePref(data)
	case "extension_ui_stream":
		h.forwardUIStream(ctx, c, data)
	case string(extwire.ExtTerminalActionOpen), string(extwire.ExtTerminalActionSubscribe), string(extwire.ExtTerminalActionInput), string(extwire.ExtTerminalActionResize), string(extwire.ExtTerminalActionClose):
		c.extTerm.Forward(ctx, c.role == roleFull && c.uiConnection != "", data, c.sendJSON, h.defaultOwner, h.extTerminalCall(c))
	case "client_hello":
		h.onClientHello(c, data)
		c.rotateSocketTraffic(time.Now(), false)
	case "notify_ack":
		h.ackNotify(c, msg.DeliveryID)
	case "ping":
		h.onAppPing(c, data)
	case "terminal_subscribe":
		if c.role != roleFull && paneAddress(msg.SessionID) { // a shell by pane: full devices only (panes.go)
			c.sendJSON(map[string]any{"type": "terminal", "machine_id": msg.MachineID, "session_id": msg.SessionID, "error": "forbidden: a terminal opened by pane needs a full device"})
			return
		}
		if c.role != roleFull && msg.Control != nil { // driving a terminal is typing into it: an answer-only device only watches
			msg.Control, msg.Takeover = nil, false
			c.sendTerm(termControlMessage(msg.MachineID, msg.SessionID, "unsupported", nil, i18n.T(c.lang(), "hub-http.watch_only")))
		}
		h.terminalSubscribeFit(ctx, c, msg.MachineID, msg.SessionID, msg.Epoch, msg.AfterSeq, msg.Control, msg.Takeover, msg.Fit && msg.Control != nil, msg.Pace)
	case "terminal_input":
		h.terminalInput(c, msg.MachineID, msg.SessionID, msg.Text, msg.Control, msg.Scroll, msg.At)
		if len(msg.Click) == 2 {
			h.terminalClick(c, msg.MachineID, msg.SessionID, msg.Click[0], msg.Click[1])
		}
		if msg.Mouse != nil {
			h.terminalMouse(c, msg.MachineID, msg.SessionID, *msg.Mouse)
		}
	case "terminal_unsubscribe":
		h.terminalUnsubscribe(c, msg.MachineID, msg.SessionID)
	case "terminal_output_auth":
		h.terminalOutputAuth(ctx, c, msg.MachineID, msg.SessionID, msg.LocalMachineID, msg.Nonce)
	case "terminal_replay":
		h.terminalReplay(c, msg.MachineID, msg.SessionID, msg.RequestID, msg.Epoch, msg.AfterSeq)
	case "fs_watch": // #2439: full devices only, like listing the folders (an answer-only device cannot)
		if c.role != roleFull {
			return
		}
		h.fsWatchSet(c, msg.MachineID, cleanFsWatch(msg.Cwd, msg.Paths, msg.Git))
	case "herdr_open":
		h.herdrOpen(ctx, c, msg.MachineID, msg.ID, msg.SessionID, msg.Cols, msg.Rows, msg.Focus)
	case "herdr_input":
		h.herdrInput(c, msg.ID, msg.Data, msg.B64)
	case "herdr_resize":
		h.herdrResize(c, msg.ID, msg.Cols, msg.Rows)
	case "herdr_ack":
		h.herdrAck(c, msg.ID, msg.Bytes)
	case "herdr_close":
		h.herdrClose(c, msg.ID)
	case "herdr_focus": // a view shows another session or pane: herdr's focus moves with it (herdrclient.go)
		h.herdrFocus(c, msg.ID, msg.SessionID)
	case "subscribe":
		m := h.localMachine(msg.MachineID)
		if m == nil {
			return
		}
		if (c.role == roleScoped || c.role == roleReadOnly) && !h.scopedPublicSession(m.cfg.ID, msg.SessionID) || c.role == roleExtension && !c.extSocket.SessionVisible(m.cfg.ID, msg.SessionID) {
			return
		}
		// A deletion either clears this watch or is visible before it is added.
		key := [2]string{m.cfg.ID, msg.SessionID}
		h.mu.Lock()
		if m.conversationDeleted(msg.SessionID) {
			h.mu.Unlock()
			c.sendJSON(deletedConversationEvent(m.cfg.ID, msg.SessionID))
			return
		}
		a := h.audienceLocked()
		c.mu.Lock()
		already := c.subs[key]
		c.subs[key] = true
		c.lazy, c.fold = c.lazy || msg.LazyImages, c.fold || msg.FoldWork
		c.mu.Unlock()
		a.subscribe(c, key)
		h.mu.Unlock()
		if !already {
			m.watcherJoined(msg.SessionID)
			h.fleetClientsChanged()
		}
		h.sendLiveText(c, m.cfg.ID, msg.SessionID)
		m.replayLiveTools(c, msg.SessionID)
		// Watch setup can wait for the node and must leave the socket reader free.
		c.subWG.Start(ctx, key, func() { m.syncWatchWithRetry(ctx, msg.SessionID) }, func(sub context.Context) {
			h.sendBacklog(sub, c, m, msg.SessionID, msg.SinceSeq)
		})
	case "unsubscribe":
		m := h.localMachine(msg.MachineID)
		if m == nil {
			return
		}
		key := [2]string{m.cfg.ID, msg.SessionID}
		h.mu.Lock()
		c.mu.Lock()
		had := c.subs[key]
		delete(c.subs, key)
		c.mu.Unlock()
		h.bus.audience.unsubscribe(c, key)
		h.mu.Unlock()
		c.subWG.Cancel(key)
		if had {
			m.watcherLeft(msg.SessionID)
			h.fleetClientsChanged()
			go m.syncUnwatch(msg.SessionID)
		}
	case "register_phone":
		if c.role != roleFull { // runs tools on behalf of claude: not for an answer-only device
			return
		}
		simulator := msg.Simulator != nil && *msg.Simulator
		tools, cli := splitRuntimeCLI(msg.Tools)
		if cli && len(tools) == 0 {
			// Only a script-driven simulator gets runtime CLI access.
			h.mu.Lock()
			wasPhone := c.phone
			c.runtimeCLI, c.sim, c.name, c.since = true, simulator, msg.DeviceName, time.Now()
			c.phone, c.phonePhysical, c.phoneToolNames = false, false, nil
			h.ext.phoneReady.Drop(c, c.device, c.since)
			h.mu.Unlock()
			h.noteClientAppSimulator(c, simulator)
			if wasPhone {
				h.devicesChanged()
			}
			return
		}
		deviceID := cmp.Or(msg.DeviceID, c.device, "legacy")
		h.mu.Lock()
		c.phone, c.sim, c.name, c.since, c.pushDevice = true, simulator, msg.DeviceName, time.Now(), msg.DeviceID
		c.runtimeCLI, c.phoneID = cli, deviceID
		c.phonePhysical = msg.Simulator != nil && !simulator && userDeviceWrite(principalOf(ctx))
		c.phoneToolNames = map[string]bool{}
		for _, tool := range tools {
			c.phoneToolNames[tool.Name] = true
		}
		h.phoneReadyLocked(c, msg.Platform)
		h.mu.Unlock()
		h.noteClientAppSimulator(c, simulator)
		h.devicesChanged()
		if strings.HasPrefix(c.device, "pair_") {
			// Pairing registrations are transient. The device re-registers after exchanging its token.
			return
		}
		// Reissue pending push-start answers off the reader when the device returns.
		h.live.phoneConnectedLater(msg.DeviceID, c.device)
		h.setPhoneTools(db.PhoneToolRegistration{DeviceID: deviceID, Platform: msg.Platform, CredentialID: c.device, Tools: tools})
	case "register_desktop":
		h.registerDesktop(c, msg.DeviceName, msg.DeviceID)
	case "unregister_desktop":
		h.unregisterDesktop(c)
	case "seen":
		if m := h.localMachine(msg.MachineID); m != nil && msg.SessionID != "" && h.allowSeen(ctx, msg.Manual) {
			h.markSeen(m.cfg.ID, msg.SessionID, msg.Manual, msg.ObservedAt)
		}
	case "interaction_seen":
		if c.isHeadset() {
			h.reported.headsets.Seen(c, c.device, data)
		}
		if c.role == roleFull && !c.runtimeCLI && msg.InteractionID != "" {
			h.markInteractionSeen(msg.InteractionID)
		}
	case "wearing_state":
		if c.isHeadset() && (c.role == roleFull || c.role == "") && !c.runtimeCLI {
			h.reported.headsets.Wearing(c, c.device, data)
		}
	case "tool_result":
		if c.role != roleFull {
			return
		}
		h.phoneReplies.Deliver(msg.CallID, proto.ToolResult{Content: msg.Content, IsError: msg.IsError})
	case "device_relay_register":
		h.onDeviceRelayRegister(c, data)
	case "device_relay_unregister":
		h.onDeviceRelayUnregister(c, data)
	case "device_relay_result":
		h.onDeviceRelayResult(c, data)
	}
}

// backlogPages caps catch-up at 4,000 items and signals remaining pages.
const backlogPages = sessioncache.BacklogMaxPages

func (m *Machine) cacheSession(sid string) (sessioncache.Key, sessioncache.Session) {
	row, listed := m.session(sid)
	return sessioncache.NewKey(m.cfg.ID, sid), sessioncache.NewSession(listed, listed && row.Assistant && row.PaneID == "",
		m.conversationDeleted(sid) || listed && row.IsDeleted(), row.Rev)
}

func (h *Hub) sendBacklog(ctx context.Context, c *client, m *Machine, sid string, since int) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defer h.enterForegroundRead(m)()
	c.mu.Lock()
	lazy, fold, platform := c.lazy, c.fold, c.meta.Platform
	c.mu.Unlock()
	key, session := m.cacheSession(sid)
	tip := m.backlogTip(&h.sessionCache, key, sid)
	policy := sessioncache.NewBacklogRetryPolicy(sessioncache.DefaultBacklogRetryDelays, sessioncache.DefaultBacklogAttemptTimeout, func(err error) bool { return !errors.Is(err, errOffline) })
	h.sessionCache.RunBacklog(ctx, key, session, sid, since, lazy, fold, !m.reachable(), tip.Seq(), policy, sessioncache.NewBacklogCallbacks(
		func(callCtx context.Context, params map[string]any, out *sessioncache.Page) error {
			return m.call(callCtx, "session.items", params, out)
		},
		func(res sessioncache.Page, moreAfter, batchMore bool) bool {
			if !res.Stale() {
				h.noteInlineViewPage(m.cfg.ID, sid, res.Items(), res.History(), res.MoreAfter())
			}
			items := res.Items()
			if since == 0 {
				items = h.markSettledReplyPlaceholders(ctx, m, sid, items)
			}
			items = transcripttext.ClientItems(c.lang(), transcripttext.DrawsOf(platform, c.has), transcripttext.Items(c.lang(), h.withInjected(items)))
			if lazy {
				items = proto.WithoutImageData(items)
			}
			opts := itemsFrameOpts{
				machineID: m.cfg.ID, sessionID: sid, items: items, backlog: true, moreAfter: moreAfter, batchMore: batchMore,
				span:    itemSpan{History: res.History(), FromSeq: res.FromSeq(), ToSeq: res.ToSeq(), ClearFloorSeq: res.ClearFloorSeq(), CommittedToSeq: res.CommittedToSeq()},
				partial: res.Partial(), fallback: res.Fallback(), stale: res.Stale(),
			}
			if since == 0 {
				hasMore := res.HasMore()
				opts.hasMore = &hasMore
			}
			if frames, err := marshalItemsFrames(opts); err == nil {
				if !m.queueConversationBacklog(sid, func() {
					sessioncache.QueueBacklog(ctx, frames, c.queue)
				}) {
					if ctx.Err() == nil {
						c.sendJSON(deletedConversationEvent(m.cfg.ID, sid))
					}
					return false
				}
			}
			return true
		},
		func(after int, err error) {
			_, raw := callErrBytes(c.lang(), err)
			c.sendJSON(sessioncache.BacklogErrorFrame(raw, m.cfg.ID, sid, since, after, err, tip))
		},
	))
}

// itemSpan passes the node's transcript bounds through to clients.
type itemSpan struct {
	History        string `json:"history,omitempty"`
	FromSeq        *int   `json:"from_seq,omitempty"`
	ToSeq          *int   `json:"to_seq,omitempty"`
	ClearFloorSeq  *int   `json:"clear_floor_seq,omitempty"`
	CommittedToSeq *int   `json:"committed_to_seq,omitempty"`
}

// userDeviceWrite says whether p is one of the user's own signed-in devices with a full credential: a device token the
// store holds, never the hub's token, a pairing code, an extension's token or a scoped, read-only or answer-only one.
func userDeviceWrite(p principal) bool {
	return p.registeredDevice && p.Role == roleFull && p.ID != "" && p.PairHash == "" && p.Extension == ""
}

// An authenticated URL supplies the entire declaration, even when a legacy signature carries none.
func (h *Hub) admitClient(w http.ResponseWriter, r *http.Request, who principal) *http.Request {
	var client requestClient
	if who.signed != nil {
		client = who.signed.client()
	} else {
		client = declaredClient(r)
	}
	ctx := context.WithValue(r.Context(), principalKey{}, who)
	r = r.WithContext(context.WithValue(ctx, requestClientKey{}, client))
	switch who.Role {
	case roleLink, roleLinkPair, federation.RolePeer, federation.RolePeerPair, roleExtension:
		return r
	}
	if h.stopping.Load() || h.quiesce.switching.Load() {
		if h.recoveryRequest(r) {
			return r
		}
		writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-selfupdate.err_restarting"))
		return nil
	}
	if r.URL.Path != "/api/v1/ws" { // the app's events show what the hub has at once; its requests need the manager
		h.slot.AwaitManager(r.Context()) // a slot that just started: its built-in manager is not on the bus yet
	}
	code, err := client.incompatibility(h.admissionPolicy())
	if err == nil || h.recoveryRequest(r) || h.scopedDeviceRoute(r) == assistantwire.ScopeA2A {
		return r
	}
	if allow, selfList := h.recoveryAdmitted(r, who, code); allow {
		if selfList {
			r = r.WithContext(compat.WithRecoverySelfList(r.Context()))
		}
		return r
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/ws" {
		h.rejectClientWS(w, r, code, err)
	} else {
		apierr.WriteProtocolConflict(w, code, err)
	}
	return nil
}

// recoveryAdmitted applies the code-aware part of the recovery whitelist: hub_too_old opens the
// update lifecycle, and both rejection codes let a device reach its own credential.
func (h *Hub) recoveryAdmitted(r *http.Request, who principal, code string) (allow, selfList bool) {
	if h.apiMux == nil {
		return false, false
	}
	_, pattern := h.apiMux.Handler(r)
	id := r.PathValue("id") // populated when admission runs inside a routed handler (tests/voice)
	if id == "" {
		id = compat.SelfTokenID(r.URL.Path)
	}
	return compat.RecoveryAdmit(code, pattern, id, who.ID)
}

func (h *Hub) recoveryRequest(r *http.Request) bool {
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/browser-login/approve" {
		return true
	}
	if h.apiMux == nil {
		return false
	}
	_, pattern := h.apiMux.Handler(r)
	return compat.IsStaticRecoveryPattern(pattern)
}

func (h *Hub) rejectClientWS(w http.ResponseWriter, r *http.Request, code string, reason error) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{wsAuthSubprotocol}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if wsjson.Write(ctx, conn, compat.ProtocolRejectionHello(h.version, h.build.Number)) == nil {
		_ = wsjson.Write(ctx, conn, compat.ProtocolRejectionError(code, i18n.Localize(reason, h.requestLang(r))))
	}
	_ = conn.Close(websocket.StatusPolicyViolation, code)
}

// rejectClientHello closes a live socket whose client_hello declared a protocol below the floor
// after the handshake had already passed. The error frame matches the handshake rejection shape.
func (h *Hub) rejectClientHello(c *client, code string, reason error) {
	c.frameMu.Lock() // writeWS waits, then finds the socket closed: no queued frame comes between the error and the close
	defer c.frameMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = wsjson.Write(ctx, c.conn, compat.ProtocolRejectionError(code, i18n.Localize(reason, c.lang())))
	_ = c.conn.Close(websocket.StatusPolicyViolation, code)
}
