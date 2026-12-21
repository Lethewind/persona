package httpauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestMachineRevokeHandlersHTTP(t *testing.T) {
	now := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
	revoked := map[wireids.MachineID]machineremove.RevocationRecord{}
	deps := MachineRevokeDeps{
		Revoke: func(_ context.Context, id wireids.MachineID, reason, actor, via string) (machineremove.RevokeResult, error) {
			rec := machineremove.RevocationRecord{
				MachineID:  id,
				MachineUID: devicewire.NodeUID("uid-" + string(id)),
				Reason:     reason,
				RevokedBy:  actor,
				RevokedAt:  now,
			}
			revoked[id] = rec
			return machineremove.RevokeResult{
				Record:             rec,
				CredentialsRevoked: 2,
				ConnectorRevoked:   true,
				MembersNotified:    []wireids.HubID{"member-1"},
				MembersDeferred:    []wireids.HubID{"member-offline"},
			}, nil
		},
		Unrevoke: func(_ context.Context, id wireids.MachineID, _, _ string) (machineremove.UnrevokeResult, error) {
			_, ok := revoked[id]
			delete(revoked, id)
			return machineremove.UnrevokeResult{
				MachineID:       id,
				Unrevoked:       ok,
				RePairRequired:  true,
				MembersNotified: []wireids.HubID{"hub-m1"},
				MembersDeferred: []wireids.HubID{"hub-m2"},
			}, nil
		},
		List: func(_ context.Context) ([]machineremove.RevocationRecord, error) {
			out := make([]machineremove.RevocationRecord, 0, len(revoked))
			for _, r := range revoked {
				out = append(out, r)
			}
			return out, nil
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		ServeMachineRevoke(w, r, deps, "admin", "admin")
	})
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/unrevoke", func(w http.ResponseWriter, r *http.Request) {
		ServeMachineUnrevoke(w, r, deps, "admin", "admin")
	})
	mux.HandleFunc("GET /api/v1/admin/machines/revoked", func(w http.ResponseWriter, r *http.Request) {
		ServeMachineRevokedList(w, r, deps)
	})

	// 1. Revoke with reason.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/machines/laptop-1/revoke", strings.NewReader(`{"reason":"lost in transit"}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST revoke status = %d body=%s", w.Code, w.Body.String())
	}
	var revResp MachineRevokeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &revResp); err != nil {
		t.Fatalf("decode revoke response: %v", err)
	}
	if !revResp.OK || revResp.Revocation.MachineID != "laptop-1" || revResp.Revocation.Reason != "lost in transit" ||
		revResp.CredentialsRevoked != 2 || !revResp.ConnectorRevoked {
		t.Fatalf("unexpected revoke response: %+v", revResp)
	}

	// 2. Reject unknown JSON field strictly.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/admin/machines/laptop-1/revoke", strings.NewReader(`{"bogus":true}`))
	wBad := httptest.NewRecorder()
	mux.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown field, got %d body=%s", wBad.Code, wBad.Body.String())
	}

	// 3. List revoked machines.
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/admin/machines/revoked", nil)
	wList := httptest.NewRecorder()
	mux.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("GET revoked status = %d body=%s", wList.Code, wList.Body.String())
	}
	var listResp MachineRevokedListResponse
	if err := json.Unmarshal(wList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listResp.Revoked) != 1 || listResp.Revoked[0].MachineID != "laptop-1" {
		t.Fatalf("unexpected revoked list: %+v", listResp)
	}

	// 4. Unrevoke with empty body (allowed) returns re_pair_required=true.
	reqUn := httptest.NewRequest(http.MethodPost, "/api/v1/admin/machines/laptop-1/unrevoke", nil)
	wUn := httptest.NewRecorder()
	mux.ServeHTTP(wUn, reqUn)
	if wUn.Code != http.StatusOK {
		t.Fatalf("POST unrevoke status = %d body=%s", wUn.Code, wUn.Body.String())
	}
	var unResp MachineUnrevokeResponse
	if err := json.Unmarshal(wUn.Body.Bytes(), &unResp); err != nil {
		t.Fatalf("decode unrevoke response: %v", err)
	}
	if !unResp.OK || !unResp.Unrevoked || !unResp.RePairRequired || unResp.MachineID != "laptop-1" ||
		len(unResp.MembersNotified) != 1 || unResp.MembersNotified[0] != "hub-m1" ||
		len(unResp.MembersDeferred) != 1 || unResp.MembersDeferred[0] != "hub-m2" {
		t.Fatalf("unexpected unrevoke response: %+v", unResp)
	}

	// 5. Reject invalid machine IDs (whitespace, control/NUL, >128 bytes, invalid UTF-8) with 400 bad_request.
	longID := strings.Repeat("a", 129)
	for _, badID := range []string{"bad id", "bad\x00id", "bad\nid", longID, string([]byte{0xff, 0xfe})} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/machines/x/revoke", nil)
		req.SetPathValue("id", badID)
		w := httptest.NewRecorder()
		ServeMachineRevoke(w, req, deps, "admin", "admin")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"bad_request"`) {
			t.Fatalf("invalid id %q revoke: status=%d body=%s, want 400 bad_request", badID, w.Code, w.Body.String())
		}
		wUnBad := httptest.NewRecorder()
		ServeMachineUnrevoke(wUnBad, req, deps, "admin", "admin")
		if wUnBad.Code != http.StatusBadRequest || !strings.Contains(wUnBad.Body.String(), `"bad_request"`) {
			t.Fatalf("invalid id %q unrevoke: status=%d body=%s, want 400 bad_request", badID, wUnBad.Code, wUnBad.Body.String())
		}
	}
}

func TestAdminMachineHandlersBlockRevokedMachine(t *testing.T) {
	a := New(Deps{
		Machines: MachineDeps{
			IsMachineRevoked: func(id wireids.MachineID, _ devicewire.NodeUID) bool {
				return id == "revoked-mac"
			},
			KnownEntry: func(id string) *MachineEntry {
				return &MachineEntry{ID: id, Kind: KindLink}
			},
			LinkPairable: func() bool { return true },
		},
	})

	// POST /api/v1/admin/machines/{id}/{link-pair,connector,reconnect} and POST /api/v1/admin/machines return 403 machine_revoked.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/link-pair", a.HandleMachineLinkPair)
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/connector", a.HandleMachineConnector)
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/reconnect", a.HandleMachineReconnect)
	mux.HandleFunc("POST /api/v1/admin/machines", a.HandleCreateMachine)

	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/v1/admin/machines/revoked-mac/link-pair", `{}`},
		{"/api/v1/admin/machines/revoked-mac/connector", `{"pair_link":"persona://connector?a=127.0.0.1:1&fp=x&code=y"}`},
		{"/api/v1/admin/machines/revoked-mac/reconnect", `{}`},
		{"/api/v1/admin/machines", `{"id":"revoked-mac","kind":"link"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"machine_revoked"`) {
			t.Fatalf("%s: status=%d body=%s, want 403 machine_revoked", tc.path, w.Code, w.Body.String())
		}
	}
}
