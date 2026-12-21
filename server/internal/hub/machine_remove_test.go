package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func diskMachineIDs(t *testing.T, h *Hub) []string {
	t.Helper()
	var f struct{ Machines []struct{ ID string } }
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	meshNoError(t, err)
	out := []string{}
	for _, m := range f.Machines {
		out = append(out, m.ID)
	}
	return out
}

// A signed-in full device removes a paired computer through DELETE /api/v1/machines/{id}; the hub advertises
// machine_remove, removes the hub.json entry, reports restart.required, and rejects unknown or non-full callers.
func TestDeviceRemovesAComputer(t *testing.T) {
	h := renameHub(t)
	if !slices.Contains(h.features(), featureMachineRemove) {
		t.Fatal("the hub does not advertise machine_remove")
	}
	code, out := call(t, h.routes(), "DELETE", "/api/v1/machines/ren-b", h.cfg.Token, "")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("DELETE /api/v1/machines/ren-b: %d %v", code, out)
	}
	restart, ok := out["restart"].(map[string]any)
	if !ok || restart["required"] != true {
		t.Fatalf("expected restart.required=true for hub.json removal, got %v", out["restart"])
	}
	if got := diskMachineIDs(t, h); !slices.Equal(got, []string{"ren-a"}) {
		t.Fatalf("hub.json machines after delete = %v, want [ren-a]", got)
	}

	// Removing an unknown computer (or already removed) answers 404 not_found.
	code, out = call(t, h.routes(), "DELETE", "/api/v1/machines/ren-b", h.cfg.Token, "")
	if code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("second delete: %d %v", code, out)
	}
	code, out = call(t, h.routes(), "DELETE", "/api/v1/machines/unknown", h.cfg.Token, "")
	if code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("unknown machine: %d %v", code, out)
	}

	// Admin route shares the exact same Hub.removeMachine path and removes ren-a.
	adminMux := http.NewServeMux()
	h.adminMachineRoutes(adminMux)
	code, out = call(t, adminMux, "DELETE", "/api/v1/admin/machines/ren-a", h.cfg.Token, "")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("DELETE /api/v1/admin/machines/ren-a: %d %v", code, out)
	}
	if got := diskMachineIDs(t, h); len(got) != 0 {
		t.Fatalf("hub.json machines after admin delete = %v, want empty", got)
	}
}

// Non-full devices (answer-only, read-only, extension, or pairing stand-ins) receive 403 forbidden and cannot remove any computer.
func TestDeviceRemoveRequiresFullPrincipal(t *testing.T) {
	h := renameHub(t)
	mux := http.NewServeMux()
	h.machineRemoveRoutes(mux)

	for _, tc := range []struct {
		name string
		p    principal
	}{
		{name: "answer_role", p: principal{ID: "dev-watch", Role: roleAnswer}},
		{name: "readonly_role", p: principal{ID: "dev-ro", Role: roleReadOnly}},
		{name: "pair_standin", p: principal{ID: "dev-phone", Role: roleFull, PairHash: "pair-hash"}},
		{name: "extension_role", p: principal{ID: "ext-1", Role: roleExtension}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("DELETE", "/api/v1/machines/ren-a", nil)
			req = req.WithContext(context.WithValue(req.Context(), principalKey{}, tc.p))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out["code"] != "forbidden" {
				t.Fatalf("code=%v, want forbidden", out["code"])
			}
		})
	}
	if got := diskMachineIDs(t, h); !slices.Equal(got, []string{"ren-a", "ren-b"}) {
		t.Fatalf("hub.json mutated on forbidden call: %v", got)
	}
}

// Removing a computer on the primary removes it from the member hub that has it too (#33195): one only the member
// has (it was 404 not_found), and one both hubs have (it came back at once as the member's computer).
func TestCenterRemovesAMembersComputer(t *testing.T) {
	box, lap := newMeshNode("uid-box", "box", "s1"), newMeshNode("uid-lap", "lap", "s2")
	box.resident, lap.resident = true, true
	center := startTestHub(t, hubB, "Office", []MachineConfig{{ID: "box", Kind: "ssh"}}, []*meshNode{box})
	member := startTestHub(t, hubA, "Home", []MachineConfig{{ID: "lap", Kind: kindLink}, {ID: "box2", Kind: kindLink}}, []*meshNode{lap, box})
	for _, mh := range []*testHub{center, member} { // hub.json as a hub that was set up has it
		b, _ := json.Marshal(map[string]any{"token": "t", "machines": mh.h.cfg.Machines})
		meshNoError(t, os.WriteFile(filepath.Join(mh.h.cfg.dir, "hub.json"), b, 0o600))
	}
	joinAtCenter(t, member, center, hubB)
	tok, _ := center.deviceToken(t, roleFull)
	eventually(t, 20*time.Second, "lap as the member's computer, box with a second path through the member", func() bool {
		ms := center.machines(t, tok)
		return len(ms) == 2 && ms["lap"].Kind == viaHub && len(ms["box"].Paths) == 2
	})
	remove := func(id string, wantCenter, wantMember []string) {
		t.Helper()
		code, b := center.do(t, "DELETE", "/api/v1/machines/"+id, tok, "")
		if code != http.StatusOK || !strings.Contains(string(b), `"member_restart":["Home"]`) {
			t.Fatalf("DELETE %s on the primary: %d %s", id, code, b)
		}
		if c, m := diskMachineIDs(t, center.h), diskMachineIDs(t, member.h); !slices.Equal(c, wantCenter) || !slices.Equal(m, wantMember) {
			t.Fatalf("after removing %s: the primary's hub.json %v (want %v), the member's %v (want %v)", id, c, wantCenter, m, wantMember)
		}
	}
	remove("lap", []string{"box"}, []string{"box2"})
	remove("box", nil, nil)
}

func TestCompromisedNodeRevocationHubGuards(t *testing.T) {
	h := renameHub(t)
	h.devices.entries = append(h.devices.entries, MachineConfig{ID: "rev-link", Name: "Rev Link", Kind: kindLink}, MachineConfig{ID: "rev-ssh", Name: "RevSSH", Kind: kindSSH, SSHHost: "rev-ssh.local"})
	h.trust.revocations.Add(machineremove.RevocationRecord{MachineID: "rev-link", MachineUID: "uid-rev", RevokedBy: "center"})
	h.trust.revocations.Add(machineremove.RevocationRecord{MachineID: "rev-ssh", RevokedBy: "admin"})

	// 1. [P0 #1 Bug B + Pass 2 P2] Relayed spoofed hubRecord must NOT sync, while direct duplicate from Center DOES sync.
	h.public.id, h.mesh.running, h.mesh.group, h.mesh.groupUnread = "hub-member", true, meshGroup{Center: "hub-center", Term: 5}, false
	h.mesh.peers, h.mesh.records, h.mesh.seenAt, h.mesh.changed = map[string]db.Peer{"hub-rogue": {HubID: "hub-rogue"}, "hub-center": {HubID: "hub-center"}}, map[string]*hubRecord{}, map[string]time.Time{}, make(chan struct{})
	rogue, centerPeer := &peerLink{HubID: "hub-rogue", Ctx: t.Context()}, &peerLink{HubID: "hub-center", Ctx: t.Context()}
	h.mesh.links = map[string]*peerLink{"hub-rogue": rogue}
	triRec := &hubRecord{HubID: "hub-center", Center: "hub-center", Term: 5, Epoch: 99, Rev: 1, RevokedSync: true, RevokedMachines: []wireids.MachineID{"rev-link", "rev-ssh", "rev-tri"}}
	h.meshRecord(rogue, triRec)
	if h.mesh.records["hub-center"] == nil || h.isMachineRevoked("rev-tri", "") || !h.isMachineRevoked("rev-link", "") {
		t.Fatal("relayed hubRecord failed to record or unexpectedly synced revocations")
	}
	h.mesh.links = map[string]*peerLink{"hub-center": centerPeer}
	h.meshRecord(centerPeer, triRec)
	eventually(t, 3*time.Second, "direct duplicate Center hubRecord syncs rev-tri", func() bool { return h.isMachineRevoked("rev-tri", "") })
	h.mesh.running = false

	// 2. [P0 #2] devicesConfigFor skips revoked machines so ShareAuthorities omits them and real PG share_machine_authorities stays retired.
	if _, ok := h.devicesConfigFor(h.devicesOwner()).ShareAuthorities["rev-link"]; ok {
		t.Fatal("devicesConfigFor exposed ShareAuthorities for revoked machine")
	}
	if dsn := strings.TrimSpace(os.Getenv("PERSONA_TEST_DATABASE_URL")); dsn != "" {
		pgDB, err := db.Open(t.Context(), dsn, db.HubSet)
		meshNoError(t, err)
		t.Cleanup(func() { pgDB.Close() })
		mgrID := h.devicesOwner()
		meshNoError(t, pgDB.SaveBusIdentity(t.Context(), db.BusIdentity{ID: mgrID, Role: bus.RoleManager, Name: "Mgr"}, "hash-mgr-"+mgrID))
		route, err := pgDB.ShareRouting(t.Context(), h.hubID(), "rev-link", mgrID)
		meshNoError(t, err)
		h.store = pgDB
		_, err = machineremove.RevokeMachine(t.Context(), revokePort{h}, "rev-link", "uid-rev", "compromised", "admin", "admin")
		meshNoError(t, err)
		if cfg2 := h.devicesConfigFor(mgrID); cfg2.ShareAuthorities["rev-link"].Generation != "" {
			t.Fatalf("devicesConfigFor exposed ShareAuthorities after PG revoke: %+v", cfg2.ShareAuthorities["rev-link"])
		}
		if err := pgDB.VerifyShareAuthority(t.Context(), mgrID, route.Authority); err == nil {
			t.Fatal("CRITICAL: devicesConfigFor resurrected retired share_machine_authorities row in PG")
		}
		_, _ = pgDB.UnrevokeMachine(t.Context(), "rev-link")
		h.trust.revocations.Add(machineremove.RevocationRecord{MachineID: "rev-link", MachineUID: "uid-rev", RevokedBy: "center"})
	}

	// 3. [P0 #3] All 5 Hub bypass paths reject revoked machines.
	if _, err := h.newPairCodeAt(t.Context(), "rev-link", "https://hub.example"); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("newPairCodeAt = %v, want revoked", err)
	}
	if _, _, err := h.computerForScoped(t.Context(), "rev-link", nil, false, "admin", ""); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("computerForScoped(add==nil) = %v, want revoked", err)
	}
	if _, _, err := h.computerForScoped(t.Context(), "", &machineAddRequest{Name: "Rev Link"}, false, "admin", ""); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("computerForScoped(reuse by name) = %v, want revoked", err)
	}
	if err := h.addMachine(&MachineConfig{ID: "rev-link", Kind: kindLink}, "admin"); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("addMachine = %v, want revoked", err)
	}
	if err := h.addSSHMachine(t.Context(), &MachineConfig{ID: "rev-ssh", SSHHost: "rev-ssh.local"}, "admin"); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("addSSHMachine = %v, want revoked", err)
	}
	c := &busConn{ident: db.BusIdentity{ID: h.devicesOwner(), Role: bus.RoleManager}}
	if err := h.linkSwitchReady(t.Context(), c, devicewire.LinkSwitchBegin{MachineID: "rev-ssh", SSHHost: "rev-ssh.local"}, "op-1"); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("linkSwitchReady = %v, want revoked", err)
	}
	var rpcErr *rpc.Error
	if _, err := busMethods[devicewire.MethodRequest](h, t.Context(), c, json.RawMessage(`{"machine_id":"rev-link","method":"node.info"}`)); !errors.As(err, &rpcErr) || rpcErr.Code != "machine_revoked" {
		t.Fatalf("RequestMethod = %v, want machine_revoked", err)
	}
	if _, err := busMethods[devicewire.MethodConnected](h, t.Context(), c, json.RawMessage(`{"machine_id":"rev-link"}`)); !errors.As(err, &rpcErr) || rpcErr.Code != "machine_revoked" {
		t.Fatalf("ConnectedMethod = %v, want machine_revoked", err)
	}
	if _, err := busMethods[devicewire.MethodRename](h, t.Context(), c, json.RawMessage(`{"machine_id":"rev-link","name":"New"}`)); !errors.As(err, &rpcErr) || rpcErr.Code != "machine_revoked" {
		t.Fatalf("RenameMethod = %v, want machine_revoked", err)
	}
	if err := (&busNode{h: h, id: "rev-link"}).Call(t.Context(), "session.start", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "machine_revoked" {
		t.Fatalf("busNode.Call = %v, want machine_revoked", err)
	}
	busEvents[devicewire.EventNode](h, c, json.RawMessage(`{"machine_id":"rev-link","event":"x"}`))

	// 4. [Pass 2 P0/P1] Revoked machines excluded from Assistant listing/calls, sessions/start, start-options, and share delegation.
	revM := newMachine(h, MachineConfig{ID: "rev-link", Kind: kindLink})
	h.machines, h.byID["rev-link"], h.devices.absorbed = append(h.machines, revM), revM, map[string]string{"rev-abs": "rev-link"}
	h.trust.revocations.Add(machineremove.RevocationRecord{MachineID: "rev-abs"})
	if ids := h.machineIDs(); slices.Contains(ids, "rev-link") || slices.Contains(ids, "rev-abs") {
		t.Fatalf("machineIDs leaked revoked machine: %v", ids)
	}
	if raw, err := (assistantLink{h}).deviceCallFrom(t.Context(), h.devicesOwner(), assistantwire.DeviceCall{Device: assistantwire.DeviceAll, Method: assistantwire.DeviceDevicesList}); err != nil || strings.Contains(string(raw), `"id":"rev-link"`) {
		t.Fatalf("DeviceDevicesList leaked revoked machine: err=%v raw=%s", err, raw)
	}
	if _, err := (assistantLink{h}).deviceCallFrom(t.Context(), h.devicesOwner(), assistantwire.DeviceCall{Device: "rev-link", Method: assistantwire.DeviceSessionsList}); err == nil {
		t.Fatal("deviceCallFrom allowed revoked machine")
	}
	if got := h.verifyShareDelegation(t.Context(), h.devicesOwner(), "rev-link", devicewire.ShareDelegationRequest{Token: "t"}); got.Verified {
		t.Fatal("verifyShareDelegation allowed revoked machine")
	}
	if code, out := call(t, h.routes(), http.MethodPost, "/api/v1/sessions", h.cfg.Token, `{"machine_id":"rev-link","cwd":"/tmp","prompt":"hi"}`); code != http.StatusForbidden || out["code"] != "machine_revoked" {
		t.Fatalf("POST /api/v1/sessions revoked = %d %v, want 403 machine_revoked", code, out)
	}
	if code, out := call(t, h.routes(), http.MethodGet, "/api/v1/machines/rev-link/launchers/claude/start-options", h.cfg.Token, ""); code != http.StatusForbidden || out["code"] != "machine_revoked" {
		t.Fatalf("start-options revoked = %d %v, want 403 machine_revoked", code, out)
	}

	// 5. [P2 #12, #14] POST /machines/{id}/confirm rejects revoked (403) and POST /machines/{id}/revoke rejects non-full principals (403).
	mux := http.NewServeMux()
	h.machineTrustRoutes(mux)
	h.machineRemoveRoutes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/machines/rev-link/confirm", nil))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"machine_revoked"`) {
		t.Fatalf("confirm revoked = %d %s, want 403 machine_revoked", w.Code, w.Body.String())
	}
	for _, p := range []principal{{ID: "w", Role: roleAnswer}, {ID: "ro", Role: roleReadOnly}, {ID: "ext", Role: roleExtension}, {ID: "p", Role: roleFull, PairHash: "h"}} {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/machines/ren-a/revoke", nil).WithContext(context.WithValue(t.Context(), principalKey{}, p)))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("revoke role=%s status=%d, want 403", p.Role, rr.Code)
		}
	}
}
