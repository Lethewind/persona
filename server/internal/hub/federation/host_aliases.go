package federation

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Lowercase Host-method forwards keep the moved cluster's original call sites
// verbatim after the *Hub -> *Peer receiver rename.
func (h *peer) hubID() string                             { return h.Host.HubID() }
func (h *peer) hubName() string                           { return h.Host.HubName() }
func (h *peer) hubNameOf(id string) string                { return h.Host.HubNameOf(id) }
func (h *peer) logf(format string, args ...any)           { h.Host.Logf(format, args...) }
func (h *peer) userLang() i18n.Lang                       { return h.Host.UserLang() }
func (h *peer) contextLang(ctx context.Context) i18n.Lang { return h.Host.ContextLang(ctx) }
func (h *peer) tlsPin() (int, string)                     { return h.Host.TLSPin() }
func (h *peer) tlsPins() (int, string, string)            { return h.Host.TLSPins() }
func (h *peer) sealKey(p string) (string, error)          { return h.Host.SealKey(p) }
func (h *peer) openKey(s string) (string, error)          { return h.Host.OpenKey(s) }
func (h *peer) isCenter() bool                            { return h.Host.IsCenter() }
func (h *peer) isMember() bool                            { return h.Host.IsMember() }
func (h *peer) centerID() string                          { return h.Host.CenterID() }
func (h *peer) group() Group                              { return h.Host.Group() }
func (h *peer) isDeviceRevoked(id string) bool            { return h.Host.IsDeviceRevoked(id) }
func (h *peer) securityError(w http.ResponseWriter, r *http.Request, st int, code string, f int) {
	h.Host.SecurityError(w, r, st, code, f)
}
func (h *peer) sourceOf(r *http.Request) bool { return h.Host.SourceIsPublic(r) }
func (h *peer) publicCert() *tls.Certificate  { return h.Host.PublicCertificate() }

func (h *peer) newPairCode(ctx context.Context, machine string) (any, error) {
	return h.Host.NewPairCode(ctx, machine)
}
func (h *peer) centerStore() CenterStore            { return h.Host.CenterStore() }
func (h *peer) peerStore() PeerStore                { return h.Host.PeerStore() }
func (h *peer) store() TokenStore                   { return h.Host.Store() }
func (h *peer) forgetUnknownTokens(hs []string)     { h.Host.ForgetUnknownTokens(hs) }
func (h *peer) revokePeerAuth(l []db.ExportedToken) { h.Host.RevokePeerAuth(l) }
func (h *peer) revoked(id string)                   { h.Host.Revoked(id) }
func (h *peer) forgetToken(id string)               { h.Host.ForgetToken(id) }
func (h *peer) meshTouch()                          { h.Host.MeshTouch() }
func (h *peer) meshRebuild()                        { h.Host.MeshRebuild() }
func (h *peer) meshPublish(force bool)              { h.Host.MeshPublish(force) }
func (h *peer) meshPersist(force bool)              { h.Host.MeshPersist(force) }
func (h *peer) fleetRegroup()                       { h.Host.FleetRegroup() }
func (h *peer) leftGroup()                          { h.Host.LeftGroup() }
func (h *peer) enterWS() bool                       { return h.Host.EnterWS() }
func (h *peer) wSDone()                             { h.Host.WSDone() }

// role constants stay in federation; root aliases them.
const (
	roleFull   = "full"
	roleAnswer = "answer"
)

func (h *peer) hubLabel(id string) string { return h.Host.HubLabel(id) }

func (h *peer) peerDialable(eps []string) []string { return h.Host.PeerDialable(eps) }
func (h *peer) plainPeerDial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	return h.Host.PlainPeerDial(ctx, d, network, addr)
}
func (h *peer) plainPeerRequest(r *http.Request) bool { return h.Host.PlainPeerRequest(r) }
func (h *peer) plainPeersOn() bool                    { return h.Host.PlainPeersOn() }
func (h *peer) plainEndpoints() []string              { return h.Host.PlainEndpoints() }

func (h *peer) endpointList() []EndpointInfo { return h.Host.EndpointList() }
func (h *peer) version() string              { return h.Host.Version() }

func (h *peer) setupPeerHTTP(l *peerLink)                     { h.Host.SetupPeerHTTP(l) }
func (h *peer) acceptPeerStream(l *peerLink, id string) error { return h.Host.AcceptPeerStream(l, id) }

func (h *peer) proposeGroupLocked(cur, g Group, promote bool) (Group, error) {
	return h.Host.ProposeGroupLocked(cur, g, promote)
}
func (h *peer) installGroup(cur, next Group, why string) { h.Host.InstallGroup(cur, next, why) }
func (h *peer) decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return h.Host.DecodeJSONBody(w, r, v, limit)
}
func (h *peer) writeBodyErr(w http.ResponseWriter, err, bad error) { h.Host.WriteBodyErr(w, err, bad) }
func (h *peer) persistGroup(ctx context.Context, qr func(context.Context, string, ...any) pgx.Row, self string, g Group, promote bool) (Group, error) {
	return h.Host.PersistGroup(ctx, qr, self, g, promote)
}

func (h *peer) authSourceKey(r *http.Request) string { return h.Host.AuthSourceKey(r) }
