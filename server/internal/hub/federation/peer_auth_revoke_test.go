package federation

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/machineremove"
)

type revokeRelayHost struct {
	Host
	selfID         string
	centerID       string
	revokeCalled   int
	unrevokeCalled int
	lastFrom       string
}

func (h *revokeRelayHost) HubID() string    { return h.selfID }
func (h *revokeRelayHost) CenterID() string { return h.centerID }
func (h *revokeRelayHost) IsCenter() bool   { return h.selfID == h.centerID }
func (h *revokeRelayHost) MachineRevoke(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.revokeCalled++
	h.lastFrom = from
	if from != h.centerID {
		return nil, errors.New("not center")
	}
	return map[string]bool{"revoked": true}, nil
}
func (h *revokeRelayHost) MachineUnrevoke(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.unrevokeCalled++
	h.lastFrom = from
	if from != h.centerID {
		return nil, errors.New("not center")
	}
	return map[string]bool{"unrevoked": true}, nil
}

func TestMeshRelayBlocksMemberForgeryOnRevokeAndUnrevoke(t *testing.T) {
	host := &revokeRelayHost{selfID: "hub-member-1", centerID: "hub-center"}
	p := &peer{Host: host}
	rogueLink := &peerLink{HubID: "hub-member-2"}
	centerLink := &peerLink{HubID: "hub-center"}
	params := json.RawMessage(`{"machine_id":"comp-1"}`)

	// 1. Empty req.From or req.From == self must be rejected.
	for _, bad := range []meshRelayReq{
		{To: "hub-member-1", From: "", TTL: meshTTL, Method: machineremove.RevokeMethod, Params: params},
		{To: "hub-member-1", From: "hub-member-1", TTL: meshTTL, Method: machineremove.RevokeMethod, Params: params},
	} {
		if _, err := p.meshRelay(t.Context(), rogueLink, bad); err == nil {
			t.Fatalf("expected invalid caller error for %+v", bad)
		}
	}

	// 2. Rogue member M2 claiming From=hub-center at first hop (TTL == meshTTL) is rejected.
	for _, method := range []string{machineremove.RevokeMethod, machineremove.UnrevokeMethod} {
		req := meshRelayReq{To: "hub-member-1", From: "hub-center", TTL: meshTTL, Method: method, Params: params}
		if _, err := p.meshRelay(t.Context(), rogueLink, req); err == nil {
			t.Fatalf("expected first-hop forgery rejected for %s", method)
		}
	}

	// 3. Rogue member M2 spoofing multi-hop relay (TTL < meshTTL, From=hub-center) MUST STILL BE REJECTED
	// because privileged revoke/unrevoke calls require direct authenticated Center link (directFrom == From == centerID).
	for _, method := range []string{machineremove.RevokeMethod, machineremove.UnrevokeMethod} {
		req := meshRelayReq{To: "hub-member-1", From: "hub-center", TTL: meshTTL - 1, Method: method, Params: params}
		if _, err := p.meshRelay(t.Context(), rogueLink, req); err == nil {
			t.Fatalf("expected multi-hop forgery rejected for %s", method)
		}
	}
	if host.revokeCalled != 0 || host.unrevokeCalled != 0 {
		t.Fatalf("forged calls reached host handlers: revoke=%d unrevoke=%d", host.revokeCalled, host.unrevokeCalled)
	}

	// 4. Rogue member M2 calling directly with its own HubID reaches host with directFrom=hub-member-2 and is rejected.
	if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
		To: "hub-member-1", From: "hub-member-2", TTL: meshTTL, Method: machineremove.UnrevokeMethod, Params: params,
	}); err == nil {
		t.Fatal("expected non-center direct member call rejected")
	}
	if host.lastFrom != "hub-member-2" {
		t.Fatalf("lastFrom = %q, want hub-member-2", host.lastFrom)
	}

	// 5. Direct authenticated Center link succeeds for both revoke and unrevoke.
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "hub-member-1", From: "hub-center", TTL: meshTTL, Method: machineremove.RevokeMethod, Params: params,
	}); err != nil {
		t.Fatalf("direct center revoke failed: %v", err)
	}
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "hub-member-1", From: "hub-center", TTL: meshTTL, Method: machineremove.UnrevokeMethod, Params: params,
	}); err != nil {
		t.Fatalf("direct center unrevoke failed: %v", err)
	}
	if host.lastFrom != "hub-center" {
		t.Fatalf("lastFrom = %q, want hub-center", host.lastFrom)
	}
}
