package hub

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	handleBus(bus.MethodCredentialRevoked, (*Hub).busCredentialRevoked)
}

// busCredentialRevoked checks durable credential state for a manager about to deliver a queued message.
func (h *Hub) busCredentialRevoked(ctx context.Context, c *busConn, raw json.RawMessage) (any, error) {
	if c.ident.Role != bus.RoleManager {
		return nil, &rpc.Error{Code: "forbidden", Message: "only managers can check device credentials"}
	}
	var p bus.DeviceCredential
	if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" {
		return nil, &rpc.Error{Code: "bad_request", Message: "credential_id is required"}
	}
	if h.isDeviceRevoked(p.ID) {
		return bus.CredentialStatus{Revoked: true}, nil
	}
	if h.store == nil {
		return nil, errors.New("no database")
	}
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return nil, err
	}
	for _, token := range tokens {
		if token.ID == p.ID {
			expired := token.ExpiresAt != nil && !time.Now().Before(*token.ExpiresAt)
			return bus.CredentialStatus{Revoked: token.RevokedAt != nil || expired}, nil
		}
	}
	return bus.CredentialStatus{Revoked: true}, nil
}

// One credential per device (docs/protocol/protocol.md "Authentication"). The pairing token in hub.json still opens everything (the CLI,
// apps from before this); an app trades it for a token of its own right after pairing and stops keeping it, so a lost
// phone is revoked alone instead of re-pairing every device. A watch gets an answer-only token: it can do what the
// watch app does (answerReads, answerWrites) and nothing else.

const (
	roleFull     = "full"
	roleScoped   = "scoped"
	roleAnswer   = "answer"
	roleReadOnly = "readonly"
	// tokenKindReadOnly is the persisted device_tokens.kind for temporary read-only verification credentials.
	tokenKindReadOnly = "readonly"
	// roleLink is a persona-link credential (link.go): it opens its machine's link and nothing else.
	roleLink = "link"
	// roleLinkPair is a pairing code made for one machine's persona-link (`personad hub pair --machine`): all it can
	// do is become that credential.
	roleLinkPair = "link_pair"
)

// principal is who a request comes from. Only the master token has an empty ID.
type principal struct {
	signed      *signedClient // only for a verified single-resource URL
	ID          string
	Name        string
	Role        string
	Kind        string // persisted enrollment kind; diagnostic fallback only
	PairHash    string
	PairExpires time.Time
	ExpiresAt   time.Time // non-zero for expiring device credentials (e.g. roleReadOnly)
	Machine     string    // roleLink, roleLinkPair: the machine in hub.json it is bound to; rolePeer: the peer's hub_id
	// roleExtension: the extension the token was made for and the scopes it opens (extension_scopes.go), and the
	// manager whose extension it is (the one that knew the token): a request that names no manager is its.
	Extension string
	Scopes    []string
	Manager   string
	// extHash, an extension token's hash: what it relays is kept under it, with Manager (relayID), which that manager
	// names when it drops the token (extwire.HubTokenRevoked). extAt: when the hub asked the managers whose it is.
	extHash string
	extAt   time.Time
	// extAuthConn binds the verdict (or its legacy snapshot) to the connection that validated the route and token.
	extAuthConn        *busConn
	extOwner           extwire.OwnerVerdict
	notifyInstallation string
	// extOpens, extScope: an extension's token opens the request's route (the manager said), else the scope it lacks.
	extOpens bool
	extScope string

	// A persisted device credential supplied this identity. Pairing codes and extensions have IDs too.
	registeredDevice bool
	// pairRedeemed: a pairing code already traded for a device token, still in its grace (pairExpires). Read from the
	// store on every request (pairing codes are never cached), so trading it again fails without a transaction.
	pairRedeemed bool
}

type principalKey struct{}

func principalOf(ctx context.Context) principal {
	if p, ok := ctx.Value(principalKey{}).(principal); ok {
		return p
	}
	return principal{Role: roleFull} // handlers called directly (tests)
}

// devTokens caches token lookups so an app's burst of requests is one query.
type devTokens struct {
	mu         sync.Mutex
	cache      map[string]cachedToken // token hash -> lookup
	touched    map[string]time.Time   // device id -> last_seen written
	revokedIDs map[string]time.Time   // device id -> revocation; fences in-flight lookups and upgrades
	failures   authLimiter
	vpnLocal   func(netip.Addr) bool // nil uses the OS interface list
	// onLink lists the IPv6 prefixes on this machine's interfaces (ingress.go); nil reads the OS interface list.
	onLink     func() []netip.Prefix
	linkCache  []netip.Prefix
	linkCached time.Time

	// extFailures are extensions' tokens' failures from the internet, apart: they gate only extensions' tokens
	// (http.go auth).
	extFailures authLimiter
	// Proxy totals are separate too: unverified extensions must not consume devices' budget.
	proxyFailures, proxyExtFailures authLimiter
	// A member's ingress (peer_http.go refuseBlockedSource): the credentials its center accepted lately, and the few
	// others a blocked source may still have the center check.
	vouched       vouchedTokens
	blockedChecks authLimiter
}

type cachedToken struct {
	p    *principal // nil: no such token
	at   time.Time
	used time.Time
}

const tokenCacheFor = 30 * time.Second

const tokenRevokedFor = 5 * time.Minute

// codeTokenStoreUnavailable (503): the token store did not answer, so there is no verdict on the token: not counted,
// and not a 401, which apps read as their credential being revoked.
const codeTokenStoreUnavailable = "token_store_unavailable"

// isRevoked requires t.mu. The database remains the authority after this window.
func (t *devTokens) isRevoked(id string) bool {
	at, ok := t.revokedIDs[id]
	return id != "" && ok && time.Since(at) < tokenRevokedFor
}

func (h *Hub) isDeviceRevoked(id string) bool {
	t := &h.devtok
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.isRevoked(id)
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// authenticate maps a bearer token to its principal; ok false for an unknown or revoked one, and for one the token
// store could not look up.
func (h *Hub) authenticate(ctx context.Context, tok string) (principal, bool) {
	p, ok, _ := h.lookupToken(ctx, tok)
	return p, ok
}

// lookupToken is authenticate with the reason a token is not accepted: err is set when the token store did not answer,
// which says nothing of the token, so the caller must not treat it as revoked (#3217).
func (h *Hub) lookupToken(ctx context.Context, tok string) (principal, bool, error) {
	if tok == "" {
		return principal{}, false, nil
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.Token)) == 1 {
		return principal{Role: roleFull}, true, nil
	}
	if strings.HasPrefix(tok, extTokenPrefix) { // the manager made it and says whose it is (extensions_link.go)
		p, ok, _, _, _ := h.authorizeExtension(ctx, tok, nil)
		return p, ok, nil
	}
	if strings.HasPrefix(tok, viewLinkPrefix) { // short-lived read-only view link (view_links.go)
		p, ok := h.lookupViewLink(tok)
		return p, ok, nil
	}
	if h.store == nil {
		if strings.HasPrefix(tok, "jd_") || strings.HasPrefix(tok, "jp_") || strings.HasPrefix(tok, "jx_") {
			return principal{}, false, errors.New("token store unavailable")
		}
		return principal{}, false, nil
	}
	if strings.HasPrefix(tok, "jx_") { // a code pairing another hub (peer_pair.go)
		p, ok := h.peerPairPrincipal(ctx, tok)
		return p, ok, nil
	}
	hash := hashToken(tok)
	if strings.HasPrefix(tok, "jp_") {
		pt, err := h.store.PairTokenByHash(ctx, hash)
		if err != nil {
			return principal{}, false, err
		}
		if pt == nil {
			return principal{}, false, nil
		}
		// Revoking the paired device expires this row, ending its redemption grace too.
		until := pairExpires(pt)
		if !time.Now().Before(until) {
			return principal{}, false, nil
		}
		role := roleFull
		if pt.MachineID != "" {
			role = roleLinkPair
		}
		return principal{ID: "pair_" + hash, Role: role, PairHash: hash, PairExpires: until, Machine: pt.MachineID, pairRedeemed: pt.UsedAt != nil}, true, nil
	}
	t := &h.devtok
	t.mu.Lock()
	c, hit := t.cache[hash]
	if hit {
		c.used = time.Now()
		t.cache[hash] = c
	}
	t.mu.Unlock()
	if !hit || time.Since(c.at) > tokenCacheFor {
		dt, err := h.store.DeviceTokenByHash(ctx, hash)
		if err != nil {
			return principal{}, false, err
		}
		c = cachedToken{at: time.Now(), used: time.Now()}
		if dt != nil {
			var expiresAt time.Time
			if dt.ExpiresAt != nil {
				expiresAt = *dt.ExpiresAt
			}
			// Fail closed: read-only sessions require a non-null expiry, and expired credentials are never accepted.
			if (dt.Role != roleReadOnly || !expiresAt.IsZero()) && (expiresAt.IsZero() || time.Now().Before(expiresAt)) {
				c.p = &principal{ID: dt.ID, registeredDevice: true, Name: dt.Name, Role: dt.Role, Kind: dt.Kind, Machine: dt.MachineID, Scopes: dt.Scopes, ExpiresAt: expiresAt}
			}
		}
		t.mu.Lock()
		if c.p != nil && t.isRevoked(c.p.ID) {
			t.mu.Unlock()
			return principal{}, false, nil
		}
		if t.cache == nil {
			t.cache, t.touched = map[string]cachedToken{}, map[string]time.Time{}
		}
		if len(t.cache) >= h.cfg.Security.cacheEntries() {
			oldestKey := ""
			var oldest time.Time
			for key, entry := range t.cache {
				if time.Since(entry.at) > tokenCacheFor {
					delete(t.cache, key)
				} else if oldestKey == "" || entry.used.Before(oldest) {
					oldestKey, oldest = key, entry.used
				}
			}
			if len(t.cache) >= h.cfg.Security.cacheEntries() {
				delete(t.cache, oldestKey)
			}
		}
		t.cache[hash] = c
		t.mu.Unlock()
	}
	if c.p == nil {
		return principal{}, false, nil
	}
	// Secondary TTL validation on every lookup (including 30s cache hits) eliminates any post-expiry window.
	if (c.p.Role == roleReadOnly && c.p.ExpiresAt.IsZero()) || (!c.p.ExpiresAt.IsZero() && !time.Now().Before(c.p.ExpiresAt)) {
		t.mu.Lock()
		delete(t.cache, hash)
		t.mu.Unlock()
		return principal{}, false, nil
	}
	t.mu.Lock()
	// A cache hit may have been copied just before revoked cleared it.
	revoked := t.isRevoked(c.p.ID)
	t.mu.Unlock()
	if revoked {
		return principal{}, false, nil
	}
	return *c.p, true, nil
}

func (h *Hub) touchDeviceToken(id string) {
	store, tokens := h.store, &h.devtok
	if store == nil || !h.quiesce.begin() {
		return
	}
	tokens.mu.Lock()
	if tokens.isRevoked(id) || time.Since(tokens.touched[id]) <= 5*time.Minute {
		tokens.mu.Unlock()
		h.quiesce.end()
		return
	}
	if tokens.touched == nil {
		tokens.touched = map[string]time.Time{}
	}
	if len(tokens.touched) >= h.cfg.Security.cacheEntries() {
		for key, at := range tokens.touched {
			if time.Since(at) >= 5*time.Minute {
				delete(tokens.touched, key)
			}
		}
		if len(tokens.touched) >= h.cfg.Security.cacheEntries() {
			for key := range tokens.touched {
				delete(tokens.touched, key)
				break
			}
		}
	}
	tokens.touched[id] = time.Now()
	tokens.mu.Unlock()
	go func() {
		defer h.quiesce.end()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = store.TouchDeviceToken(ctx, id)
	}()
}

// answerKey is a key the watch can press on a screen card it could not read: a menu's number, Esc, Return.
var answerKey = lazyre.New(`^([1-9]|esc|enter)$`)

func allowed(p principal, method, path string) bool {
	switch p.Role {
	case roleFull:
		return true
	case roleLink:
		return method == http.MethodGet && (path == link.Path || path == link.StreamPath)
	case roleLinkPair:
		return method == http.MethodPost && path == "/api/v1/auth/tokens"
	case rolePeer:
		return method == http.MethodGet && path == peerPath
	case rolePeerPair:
		return method == http.MethodPost && path == peerPairPath
	case roleAnswer:
		return httpauth.AnswerAllowed(method, path)
	}
	return false
}

// answerMayResolve is what an answer-only device may say to a card: pick an answer, say yes or no and why. Typing into a
// terminal, pressing more than a menu's key, filling in a card's fields and making a tool's approval stand (always) are
// for a full device. A screen card's own "don't ask again" is one of its options, and the watch shows it.
func answerMayResolve(r proto.Resolution) bool {
	if r.Text != "" || r.EditedText != "" || r.EditedFrom != "" || len(r.PreKeys) > 0 || r.Always || r.AlwaysAllow != nil || r.Message != "" || len(r.Values) > 0 || r.Action != "" || len(r.Content) > 0 {
		return false
	}
	return len(r.Keys) == 0 || len(r.Keys) == 1 && answerKey.MatchString(r.Keys[0])
}

// picksFreeText: the answer picks a screen card's free-text field ("Type something", screen.KindTypeSomething), alone
// or among a multi-select's options. That field takes the text the answer brings, and an answer-only device brings
// none: the node would open the field and press enter on nothing (#1185). Checked before the card is claimed, so a
// refused answer leaves it pending.
func (h *Hub) picksFreeText(id string, r proto.Resolution) bool {
	ix, ok := h.pendingInteraction(id) // as the manager told it (fleet_link.go)
	if !ok || ix.Dialog == nil {
		return false
	}
	d := ix.Dialog
	for _, k := range append([]string{r.Option}, r.Options...) {
		if o := d.Option(k); k != "" && o != nil && o.Kind == screen.KindTypeSomething {
			return true
		}
	}
	return false
}

func (h *Hub) tokenRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/auth/url-sign", h.handleURLSign)
	// Trade the caller's credential for a device token. kind "watch" gets an answer-only one; kind "link" a
	// persona-link credential for the link machine named in "machine" (link.go). A browser signing in again names its
	// earlier credential in "replaces", and that one is revoked once the new one is made, when it is a web one: a
	// browser keeps one device instead of a row of them with the same name (docs/protocol/protocol.md "Authentication").
	api.HandleFunc("POST /api/v1/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name     string          `json:"name"`
			Kind     string          `json:"kind"`
			Machine  string          `json:"machine"`
			Replaces string          `json:"replaces"`
			Scopes   json.RawMessage `json:"scopes"`
			Machines json.RawMessage `json:"machines"`
			// SystemName: what a computer's system calls it (link: persona-link pair), its name when it has none yet.
			SystemName string `json:"system_name"`
		}
		if err := decodeJSONBody(w, r, &req, 4<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		p := principalOf(r.Context())
		if p.Role != roleFull && p.Role != roleLinkPair {
			writeErr(w, http.StatusForbidden, errors.New("this device may not add devices"))
			return
		}
		if h.store == nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
			return
		}
		if req.Machines != nil {
			writeErrCode(w, http.StatusBadRequest, "unsupported_machine_restriction", errors.New("device token machine restrictions are not supported"))
			return
		}
		var scopes []string
		if req.Scopes != nil {
			if p.Role != roleFull || p.ID != "" || p.PairHash != "" {
				scopedPermissionDenied(w, "")
				return
			}
			if req.Kind != "" && req.Kind != "other" || req.Machine != "" || req.Replaces != "" {
				writeErrCode(w, http.StatusBadRequest, "invalid_scoped_device", errors.New("scoped device tokens require kind other"))
				return
			}
			if json.Unmarshal(req.Scopes, &scopes) != nil || !validDeviceScopes(scopes) {
				writeErrCode(w, http.StatusBadRequest, "invalid_device_scopes", errors.New("provide a nonempty list of distinct Agent scopes"))
				return
			}
		}
		kind, role, machine := req.Kind, roleFull, ""
		if p.Role == roleLinkPair { // made for one machine's persona-link: that credential, and no other
			if req.Machine != "" && req.Machine != p.Machine {
				writeErr(w, http.StatusForbidden, fmt.Errorf("this pairing code is for machine %q", p.Machine))
				return
			}
			kind, req.Machine = "link", p.Machine
		}
		switch kind {
		case "link":
			machine, role = req.Machine, roleLink
			if h.isMachineRevoked(wireids.MachineID(machine), "") {
				writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
				return
			}
			if mc := h.knownEntry(machine); mc == nil || mc.Kind != kindLink { // hub.json's, or one its manager keeps (devices_relay.go)
				writeErr(w, http.StatusBadRequest, fmt.Errorf("no machine %q of kind link", machine))
				return
			}
		case "watch":
			role = roleAnswer
		case "phone", "web":
		default:
			kind = "other"
		}
		if len(scopes) > 0 {
			role = roleScoped
		}
		name := strings.TrimSpace(req.Name)
		if name == "" || len([]rune(name)) > 80 {
			name = map[string]string{"phone": "iPhone", "watch": "Apple Watch"}[kind]
			if kind == "link" {
				name = h.knownEntry(machine).Name + " 的 Persona Link"
			}
			if name == "" {
				name = "设备"
			}
		}
		tok := "jd_" + randomHex(24)
		dt := db.DeviceToken{ID: "dev_" + randomHex(6), Name: name, Kind: kind, Role: role, MachineID: machine, Scopes: scopes}
		var err error
		if p.PairHash != "" {
			ok := !p.pairRedeemed // a code traded already fails as the transaction would, without running it
			if ok {
				ok, err = h.store.RedeemPairToken(r.Context(), p.PairHash, dt, hashToken(tok))
			}
			if err == nil && !ok {
				// A failed trade is a failed credential, refused and counted as the auth middleware does (http.go
				// authFailure): a blocked source gets 429. A member that forwarded the request already counts the 401
				// against the source (peer_http.go memberForward).
				failures, refused := h.authFailure(w, r, false, true)
				if refused {
					return
				}
				h.securityError(w, r, http.StatusUnauthorized, "", failures)
				return
			}
		} else {
			err = h.store.CreateDeviceToken(r.Context(), dt, hashToken(tok))
		}
		if errors.Is(err, db.ErrMachineRevoked) {
			writeErrCode(w, http.StatusForbidden, "machine_revoked", err)
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		h.logf("device token %s for %q (%s, %s)", dt.ID, name, kind, role)
		replaced := h.replaceDeviceToken(r.Context(), dt.ID, kind, req.Replaces)
		if kind == "link" {
			h.revokeOtherLinkTokens(r.Context(), machine, dt.ID)
			h.machineAudit(r.Context(), machine, "redeem", dt.ID, nil)
			h.nameAfterSystem(r.Context(), machine, req.SystemName)
		}
		if kind == "link" && h.machinePending(machine) {
			h.notifyComputerJoining(machine) // the one to confirm (machines_add.go)
		} else {
			h.notifyPairing(name, dt.ID) // also when it replaced one: a credential was still made
		}
		resp := map[string]any{"id": dt.ID, "token": tok, "role": role, "name": name, "machine": machine}
		if len(scopes) > 0 {
			resp["scopes"] = scopes
		}
		if replaced != "" {
			resp["replaced"] = replaced
		}
		writeJSON(w, resp)
	})
	api.HandleFunc("GET /api/v1/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		// A protocol-rejected device may only learn its own credential id so it can sign out.
		// Returning the full list here would expose every device on the account during recovery.
		if compat.RecoverySelfList(r.Context()) {
			writeJSON(w, map[string]string{"current": principalOf(r.Context()).ID})
			return
		}
		list := []db.DeviceToken{}
		if h.store != nil {
			var err error
			if list, err = h.store.DeviceTokens(r.Context()); err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
		}
		// push: per token, the way pushes reach the device it registered (Settings › Devices, #5998); phone: the primary
		// device for phone calls and the devices that can be it (phone_primary.go); online: credentials with a live
		// WebSocket or Persona Link right now (#15634).
		writeJSON(w, deviceTokensResponse{
			Tokens:  list,
			Current: principalOf(r.Context()).ID,
			Push:    h.push.routesByCredential(),
			Phone:   h.phonePrimaryView(list),
			Online:  h.onlineCredentials(),
		})
	})
	api.HandleFunc("DELETE /api/v1/auth/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		if h.store == nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
			return
		}
		id := r.PathValue("id")
		ok, err := h.store.RevokeDeviceToken(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if !ok {
			writeErr(w, http.StatusNotFound, errors.New("no such device"))
			return
		}
		h.revoked(id)
		h.sendRevocations(newlyReachable(nil, h.meshView()))
		writeJSON(w, map[string]any{"ok": true})
	})
}

type deviceTokensResponse struct {
	Tokens  []db.DeviceToken     `json:"tokens"`
	Current string               `json:"current"`
	Push    map[string]pushRoute `json:"push"`
	Phone   phonePrimaryView     `json:"phone"`
	Online  []string             `json:"online"`
}

func replaceableKind(kind string) bool {
	return kind == "web" || kind == "phone" || kind == "watch"
}

// revokeSameKindToken revokes a live credential only when it has the same replaceable kind (web, phone or watch), so a
// client signing in again can retire its earlier credential without touching another kind or a computer's link.
func (h *Hub) revokeSameKindToken(ctx context.Context, id, kind string) (bool, error) {
	if !replaceableKind(kind) {
		return false, nil
	}
	list, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(list, func(t db.DeviceToken) bool { return t.ID == id })
	if i < 0 || list[i].Kind != kind || list[i].RevokedAt != nil {
		return false, nil
	}
	return h.store.RevokeDeviceToken(ctx, id)
}

func (h *Hub) replaceDeviceToken(ctx context.Context, newID, kind, rawOld string) string {
	old := strings.TrimSpace(rawOld)
	if !replaceableKind(kind) || old == "" || old == newID {
		return ""
	}
	if ok, err := h.revokeSameKindToken(ctx, old, kind); err != nil {
		h.logf("device token %s: replacing %s: %v", newID, old, err)
		return ""
	} else if ok {
		h.revoked(old)
		h.sendRevocations(newlyReachable(nil, h.meshView()))
		h.logf("device token %s replaces %s", newID, old)
		return old
	}
	return ""
}

// revokeOtherLinkTokens revokes earlier live Persona Link credentials bound to the same machine_id so re-pairing a
// computer does not leave stale link rows behind (#15634). It does not run while a link switch is under way so
// rollback revokes only the switch's own credential.
func (h *Hub) revokeOtherLinkTokens(ctx context.Context, machine, keepID string) {
	if machine == "" || h.store == nil {
		return
	}
	if busy, err := h.linkSwitchUnderWay(ctx, machine); err != nil || busy {
		if err != nil {
			h.logf("device token %s: checking link switch for %s: %v", keepID, machine, err)
		}
		return
	}
	list, err := h.store.DeviceTokens(ctx)
	if err != nil {
		h.logf("device token %s: listing link tokens for %s: %v", keepID, machine, err)
		return
	}
	revokedAny := false
	for _, t := range list {
		if t.Kind != "link" || t.MachineID != machine || t.ID == keepID || t.RevokedAt != nil {
			continue
		}
		if ok, err := h.store.RevokeDeviceToken(ctx, t.ID); err != nil {
			h.logf("device token %s: revoking superseded link %s: %v", keepID, t.ID, err)
		} else if ok {
			h.revoked(t.ID)
			revokedAny = true
			h.logf("device token %s replaces link %s for machine %s", keepID, t.ID, machine)
		}
	}
	if revokedAny {
		h.sendRevocations(newlyReachable(nil, h.meshView()))
	}
}

// onlineCredentials returns the sorted distinct credential IDs with an active client WebSocket or Persona Link.
func (h *Hub) onlineCredentials() []string {
	seen := map[string]struct{}{}
	h.mu.Lock()
	for c := range h.clients {
		if c.device != "" {
			seen[c.device] = struct{}{}
		}
	}
	h.mu.Unlock()
	h.relay.mu.Lock()
	for l := range h.relay.links {
		if l.tokenID != "" {
			seen[l.tokenID] = struct{}{}
		}
	}
	h.relay.mu.Unlock()
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// forgetUnknownTokens drops the cached "no such token" answers for these token hashes, once the tokens exist here.
func (h *Hub) forgetUnknownTokens(hashes []string) {
	t := &h.devtok
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, hash := range hashes {
		if c, ok := t.cache[hash]; ok && c.p == nil {
			delete(t.cache, hash)
		}
	}
}

// revoked forgets a device's cached lookups, closes its live connections (what it relays to the manager too), stops
// its pushes and tells managers to fail its queued messages.
func (h *Hub) revoked(id string) {
	t := &h.devtok
	t.mu.Lock()
	now := time.Now()
	if t.revokedIDs == nil {
		t.revokedIDs = map[string]time.Time{}
	}
	// Prune expired records on revocation, never evicting a recent revocation for capacity.
	for deviceID, at := range t.revokedIDs {
		if now.Sub(at) >= tokenRevokedFor {
			delete(t.revokedIDs, deviceID)
		}
	}
	t.revokedIDs[id] = now
	for k, c := range t.cache {
		if c.p != nil && c.p.ID == id {
			delete(t.cache, k)
		}
	}
	// Registration holds h.mu while checking t.mu; release t.mu before taking h.mu.
	t.mu.Unlock()
	h.invalidateSignedDevice(id)
	h.forgetPeerAuthDevice(id)
	h.previewDeviceRevoked(id)
	go func() {
		_ = h.notifyManagers(bus.EventCredentialRevoked, bus.DeviceCredential{ID: id})
	}()
	h.mu.Lock()
	for deviceID, r := range h.phoneTools {
		if deviceID == id || r.CredentialID == id {
			delete(h.phoneTools, deviceID)
			delete(h.wokeAt, deviceID)
		}
	}
	delete(h.clientOS, id)
	delete(h.rings.devices, id) // its kept notify events (notifyring.go)
	var gone []*client
	for c := range h.clients {
		if c.device == id {
			c.phone = false
			gone = append(gone, c)
		}
	}
	h.mu.Unlock()
	h.wakePhoneWrites() // writes queued for a primary device that was this one may go to another now (phone_primary.go)
	for _, c := range gone {
		h.stopClientTerminalOutputs(c)
		c.conn.CloseNow()
	}
	links := h.closeLinks(id) + h.closePeerLinksOf(id)
	// Its extension calls, port forwards, live screens and previews (extension_calls.go).
	links += h.dropRelayed(id)
	if hub := h.peerForCredential(id); hub != "" { // a peer's credential: that pairing ends
		go func() {
			if _, err := h.unpairPeer(context.Background(), hub, true); err != nil {
				h.logf("mesh: unpair after revoking %s: %v", id, err)
			}
		}()
	}
	h.live.endCredential(id) // finish the end pushes while their devices are still registered
	h.push.signedOut(id)     // nil-safe; forgets the devices this credential registered (push.go)
	h.logf("device token %s revoked (%d connections closed)", id, len(gone)+links)
}
