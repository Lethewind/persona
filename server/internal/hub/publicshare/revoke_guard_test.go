package publicshare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type revokeGuardOwnerAuth struct {
	subject string
}

func (s revokeGuardOwnerAuth) OwnerSubjects(_ context.Context, _ string) ([]db.OwnerSubject, error) {
	return nil, nil
}

func (s revokeGuardOwnerAuth) AdmitOwner(_ context.Context, _, _ string) (db.OwnerBinding, func(), error) {
	sub := s.subject
	return db.OwnerBinding{CredentialID: "cred-1", Subject: &sub, Revision: 1}, func() {}, nil
}

type revokeGuardShareRouting struct {
	calls int
}

func (s *revokeGuardShareRouting) ShareRouting(_ context.Context, _, _, _ string) (db.ShareRoute, error) {
	s.calls++
	return db.ShareRoute{Authority: devicewire.ShareAuthority{Issuer: "hub-1", Machine: "rev-1", Generation: "gen-leak"}}, nil
}

func (*revokeGuardShareRouting) RetireShareMachine(_ context.Context, _, _ string) error {
	return nil
}

func (*revokeGuardShareRouting) ShareManagerByHandle(_ context.Context, _ []byte) (string, error) {
	return "", nil
}

func (*revokeGuardShareRouting) VerifyShareAuthority(_ context.Context, _ string, _ devicewire.ShareAuthority) error {
	return nil
}

type revokeGuardMachine struct {
	id string
}

func (m revokeGuardMachine) ID() string                     { return m.id }
func (m revokeGuardMachine) Derived() bool                  { return false }
func (m revokeGuardMachine) Kind() string                   { return "link" }
func (m revokeGuardMachine) KeptSessions() []proto.Session  { return nil }
func (m revokeGuardMachine) IsAssistant(proto.Session) bool { return false }

type revokeGuardHost struct {
	Host
	revoked map[wireids.MachineID]bool
	routing *revokeGuardShareRouting
	slots   chan struct{}
}

func (h *revokeGuardHost) HubID() string                                 { return "hub-1" }
func (h *revokeGuardHost) IsMember() bool                                { return false }
func (h *revokeGuardHost) RequestLang(*http.Request) i18n.Lang           { return i18n.En }
func (h *revokeGuardHost) ClaimRoute(*http.Request) bool                 { return false }
func (h *revokeGuardHost) CatalogRoute(*http.Request) bool               { return false }
func (h *revokeGuardHost) AdminWriteCheck(*http.Request) (string, error) { return "", nil }
func (h *revokeGuardHost) OwnerAuth() OwnerAuthStore                     { return revokeGuardOwnerAuth{subject: "owner-1"} }
func (h *revokeGuardHost) SingleOwnerClaim() SingleOwnerClaimStore       { return nil }
func (h *revokeGuardHost) ShareRouting() ShareRoutingStore               { return h.routing }
func (h *revokeGuardHost) ManagementSlots() chan struct{}                { return h.slots }
func (h *revokeGuardHost) MemberRefuses(http.ResponseWriter) bool        { return false }
func (h *revokeGuardHost) MachineOwner(string) string                    { return "mgr-1" }
func (h *revokeGuardHost) ManagerPresence(string) (bool, bool)           { return true, true }
func (h *revokeGuardHost) LocalMachine(id string) MachineView            { return revokeGuardMachine{id: id} }
func (h *revokeGuardHost) IsMachineRevoked(id wireids.MachineID) bool    { return h.revoked[id] }
func (h *revokeGuardHost) AdminSession(http.ResponseWriter, *http.Request) (*db.AdminSession, bool) {
	return &db.AdminSession{IDHash: "admin-hash"}, true
}

func TestShareHandlersRejectRevokedMachineBeforeShareRouting(t *testing.T) {
	routing := &revokeGuardShareRouting{}
	host := &revokeGuardHost{
		revoked: map[wireids.MachineID]bool{"rev-1": true},
		routing: routing,
		slots:   make(chan struct{}, 2),
	}
	s := NewSharing(host)

	assertRevoked := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
		}
		if out["code"] != "machine_revoked" {
			t.Fatalf("code=%v, want machine_revoked (body=%s)", out["code"], rec.Body.String())
		}
	}

	t.Run("forwardShareManagement_POST_agent_shares", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-shares", strings.NewReader(`{"machine":"rev-1"}`))
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set(assistantwire.ManagerHeader, "mgr-1")
		rec := httptest.NewRecorder()
		s.forwardShareManagement(rec, req)
		assertRevoked(t, rec)
	})

	t.Run("forwardShareManagement_path_mid", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/rev-1/sessions/s1/share-catalog", nil)
		req.SetPathValue("mid", "rev-1")
		req.SetPathValue("sid", "s1")
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set(assistantwire.ManagerHeader, "mgr-1")
		rec := httptest.NewRecorder()
		s.forwardShareManagement(rec, req)
		assertRevoked(t, rec)
	})

	t.Run("AdminSessionOwner", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/machines/rev-1/sessions/s1/owner", nil)
		req.SetPathValue("mid", "rev-1")
		req.SetPathValue("sid", "s1")
		rec := httptest.NewRecorder()
		s.AdminSessionOwner(rec, req)
		assertRevoked(t, rec)
	})

	if routing.calls != 0 {
		t.Fatalf("ShareRouting was called %d times for revoked machine, want 0", routing.calls)
	}
}
