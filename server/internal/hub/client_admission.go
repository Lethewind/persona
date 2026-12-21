package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// An authenticated URL supplies the entire declaration, even when a legacy signature carries none.
func (h *Hub) admitClient(w http.ResponseWriter, r *http.Request, who principal) *http.Request {
	var client requestClient
	if signed := who.signed; signed != nil {
		client.ClientProtocol, client.MinHubProtocol, client.Build = signed.ClientProtocol, signed.MinHubProtocol, signed.Build
		if signed.Web {
			client.Platform = "web"
		}
	} else {
		client = declaredClient(r)
	}
	ctx := context.WithValue(r.Context(), principalKey{}, who)
	r = r.WithContext(context.WithValue(ctx, requestClientKey{}, client))
	switch who.Role {
	case roleLink, roleLinkPair, rolePeer, rolePeerPair, roleExtension:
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
	code, err := client.incompatibility(proto.MinAppBuild, proto.MinClientProtocol)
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
