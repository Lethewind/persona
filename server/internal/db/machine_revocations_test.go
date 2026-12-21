package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestMachineRevocationsLifecycle(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// Seed credentials across link, peer, app, pair_tokens, and service connector_credentials.
	for _, tok := range []DeviceToken{
		{ID: "link-comp-1", Name: "Compromised Link", Kind: "link", Role: "link", MachineID: "comp-1"},
		{ID: "link-other", Name: "Other Link", Kind: "link", Role: "link", MachineID: "other-1"},
		{ID: "phone-1", Name: "Phone", Kind: "phone", Role: "full"},
		{ID: "peer-1", Name: "Peer Hub", Kind: "peer", Role: "peer", MachineID: "comp-1"},
	} {
		if err := d.CreateDeviceToken(ctx, tok, "hash-"+tok.ID); err != nil {
			t.Fatalf("CreateDeviceToken(%s): %v", tok.ID, err)
		}
	}
	if err := d.CreatePairToken(ctx, "pair-comp-1", time.Now().Add(10*time.Minute), "comp-1"); err != nil {
		t.Fatalf("CreatePairToken: %v", err)
	}
	// Seed a second pair_token already marked used (simulating 2m pairGrace window) — RevokeMachine must expire it too.
	if err := d.CreatePairToken(ctx, "pair-comp-grace", time.Now().Add(10*time.Minute), "comp-1"); err != nil {
		t.Fatalf("CreatePairToken(grace): %v", err)
	}
	if ok, err := d.RedeemPairToken(ctx, "pair-comp-grace", DeviceToken{
		ID: "link-comp-grace", Name: "Grace Link", Kind: "link", Role: "link", MachineID: "comp-1",
	}, "hash-link-comp-grace"); err != nil || !ok {
		t.Fatalf("RedeemPairToken(grace): ok=%v err=%v", ok, err)
	}
	// Seed a bus_identities manager + active share_machine_authorities row for comp-1 to verify atomic retirement.
	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "mgr-1", Role: "manager", Name: "Mgr"}, "hash-mgr-1"); err != nil {
		t.Fatalf("SaveBusIdentity: %v", err)
	}
	shareRoute, err := d.ShareRouting(ctx, "hub-1", "comp-1", "mgr-1")
	if err != nil {
		t.Fatalf("ShareRouting: %v", err)
	}
	if err := d.VerifyShareAuthority(ctx, "mgr-1", shareRoute.Authority); err != nil {
		t.Fatalf("VerifyShareAuthority before revoke: %v", err)
	}
	if err := d.SaveConnectorCredential(ctx, ConnectorCredential{
		MachineID: "comp-1",
		FP:        "fp-service-1",
		Token:     "sealed-service-token",
		Version:   "1.0.0",
	}); err != nil {
		t.Fatalf("SaveConnectorCredential: %v", err)
	}
	if err := d.SaveConnectorCredential(ctx, ConnectorCredential{
		MachineID: "other-1",
		FP:        "fp-service-other",
		Token:     "sealed-other-token",
		Version:   "1.0.0",
	}); err != nil {
		t.Fatalf("SaveConnectorCredential(other): %v", err)
	}

	// Initially not revoked.
	if ok, err := d.IsMachineRevoked(ctx, "comp-1", "uid-comp-1"); err != nil || ok {
		t.Fatalf("expected not revoked initially, got ok=%v err=%v", ok, err)
	}
	if list, err := d.ListMachineRevocations(ctx); err != nil || len(list) != 0 {
		t.Fatalf("expected empty revocations list, got %+v err=%v", list, err)
	}

	// Revoke comp-1 with UID and reason.
	res, err := d.RevokeMachine(ctx, wireids.MachineID("comp-1"), devicewire.NodeUID("uid-comp-1"), "stolen laptop", "admin")
	if err != nil {
		t.Fatalf("RevokeMachine: %v", err)
	}
	if res.AlreadyRevoked {
		t.Fatalf("expected AlreadyRevoked=false on first revoke")
	}
	if res.Record.MachineID != "comp-1" || res.Record.MachineUID != "uid-comp-1" || res.Record.Reason != "stolen laptop" || res.Record.RevokedBy != "admin" || res.Record.RevokedAt.IsZero() {
		t.Fatalf("unexpected record: %+v", res.Record)
	}
	if len(res.RevokedTokenIDs) != 2 {
		t.Fatalf("expected 2 link tokens revoked (link-comp-1 + link-comp-grace), got %+v", res.RevokedTokenIDs)
	}
	if !res.ConnectorRevoked {
		t.Fatalf("expected ConnectorRevoked=true for kind=service credential")
	}

	// Verify link tokens, BOTH unused & grace-window pair_tokens, service connector credential, and share authority are invalidated.
	if tok, err := d.DeviceTokenByHash(ctx, "hash-link-comp-1"); err != nil || tok != nil {
		t.Fatalf("expected link token revoked, got %+v err=%v", tok, err)
	}
	if tok, err := d.DeviceTokenByHash(ctx, "hash-link-comp-grace"); err != nil || tok != nil {
		t.Fatalf("expected grace link token revoked, got %+v err=%v", tok, err)
	}
	if p, err := d.PairTokenByHash(ctx, "pair-comp-1"); err != nil || p == nil || p.ExpiresAt.After(time.Now()) {
		t.Fatalf("expected pair token expired, got %+v err=%v", p, err)
	}
	if p, err := d.PairTokenByHash(ctx, "pair-comp-grace"); err != nil || p == nil || p.ExpiresAt.After(time.Now()) {
		t.Fatalf("expected used pair token expired to close pairGrace window, got %+v err=%v", p, err)
	}
	if cc, err := d.ConnectorCredential(ctx, "comp-1"); err != nil || cc != nil {
		t.Fatalf("expected connector_credentials deleted, got %+v err=%v", cc, err)
	}
	if err := d.VerifyShareAuthority(ctx, "mgr-1", shareRoute.Authority); err == nil {
		t.Fatal("expected share_machine_authorities retired atomically by RevokeMachine")
	}

	// Atomic DB guard: ShareRouting, CreateDeviceToken(role=link), CreatePairToken, SaveConnectorCredential,
	// and RedeemPairToken MUST all fail with ErrMachineRevoked while revoked.
	if _, err := d.ShareRouting(ctx, "hub-1", "comp-1", "mgr-1"); !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("ShareRouting while revoked = %v, want ErrMachineRevoked", err)
	}
	if err := d.VerifyShareAuthority(ctx, "mgr-1", shareRoute.Authority); err == nil {
		t.Fatal("VerifyShareAuthority succeeded after blocked ShareRouting")
	}
	// Defense-in-depth: even if share_machine_authorities had an unretired row, VerifyShareAuthority MUST reject revoked machines.
	if _, err := d.pool.Exec(ctx, `UPDATE share_machine_authorities SET retired_at = NULL WHERE issuer = 'hub-1' AND machine_id = 'comp-1'`); err != nil {
		t.Fatalf("force unretire for defense-in-depth check: %v", err)
	}
	if err := d.VerifyShareAuthority(ctx, "mgr-1", shareRoute.Authority); err == nil {
		t.Fatal("VerifyShareAuthority accepted unretired row while machine is in machine_revocations")
	}
	if _, err := d.pool.Exec(ctx, `UPDATE share_machine_authorities SET retired_at = now() WHERE issuer = 'hub-1' AND machine_id = 'comp-1'`); err != nil {
		t.Fatalf("restore retired_at: %v", err)
	}
	if err := d.CreateDeviceToken(ctx, DeviceToken{
		ID: "link-comp-race", Name: "Race Link", Kind: "link", Role: "link", MachineID: "comp-1",
	}, "hash-link-comp-race"); !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("CreateDeviceToken while revoked = %v, want ErrMachineRevoked", err)
	}
	if tok, err := d.DeviceTokenByHash(ctx, "hash-link-comp-race"); err != nil || tok != nil {
		t.Fatalf("CreateDeviceToken leaked live token while revoked: %+v err=%v", tok, err)
	}
	if err := d.CreatePairToken(ctx, "pair-comp-late", time.Now().Add(10*time.Minute), "comp-1"); !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("CreatePairToken while revoked = %v, want ErrMachineRevoked", err)
	}
	if p, err := d.PairTokenByHash(ctx, "pair-comp-late"); err != nil || p != nil {
		t.Fatalf("CreatePairToken leaked pair token while revoked: %+v err=%v", p, err)
	}
	if err := d.SaveConnectorCredential(ctx, ConnectorCredential{
		MachineID: "comp-1", FP: "fp-race", Token: "tok-race", Version: "1.0.0",
	}); !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("SaveConnectorCredential while revoked = %v, want ErrMachineRevoked", err)
	}
	if cc, err := d.ConnectorCredential(ctx, "comp-1"); err != nil || cc != nil {
		t.Fatalf("SaveConnectorCredential leaked credential while revoked: %+v err=%v", cc, err)
	}
	if ok, err := d.RedeemPairToken(ctx, "pair-comp-1", DeviceToken{
		ID: "link-comp-redeem-race", Name: "Race Redeem", Kind: "link", Role: "link", MachineID: "comp-1",
	}, "hash-link-comp-redeem-race"); ok || !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("RedeemPairToken while revoked = ok=%v err=%v, want false/ErrMachineRevoked", ok, err)
	}
	if tok, err := d.DeviceTokenByHash(ctx, "hash-link-comp-redeem-race"); err != nil || tok != nil {
		t.Fatalf("RedeemPairToken leaked live token while revoked: %+v err=%v", tok, err)
	}
	if _, err := d.ShareRouting(ctx, "hub-1", "other-1", "mgr-1"); err != nil {
		t.Fatalf("ShareRouting for non-revoked other-1 failed: %v", err)
	}

	// Unrelated tokens and connector credentials MUST remain untouched.
	for _, h := range []string{"hash-link-other", "hash-phone-1", "hash-peer-1"} {
		if tok, err := d.DeviceTokenByHash(ctx, h); err != nil || tok == nil {
			t.Fatalf("expected %s to stay live, got %+v err=%v", h, tok, err)
		}
	}
	if cc, err := d.ConnectorCredential(ctx, "other-1"); err != nil || cc == nil {
		t.Fatalf("expected other-1 connector credential to stay live, got %+v err=%v", cc, err)
	}

	// IsMachineRevoked matches by machine_id, by machine_uid (even with a different machine_id!), and by both.
	for _, tc := range []struct {
		name string
		id   wireids.MachineID
		uid  devicewire.NodeUID
		want bool
	}{
		{"by_id", "comp-1", "", true},
		{"by_uid_different_id", "new-alias-id", "uid-comp-1", true},
		{"by_uid_only", "", "uid-comp-1", true},
		{"by_both", "comp-1", "uid-comp-1", true},
		{"other_machine", "other-1", "uid-other-1", false},
		{"empty_both", "", "", false},
	} {
		got, err := d.IsMachineRevoked(ctx, tc.id, tc.uid)
		if err != nil || got != tc.want {
			t.Fatalf("IsMachineRevoked(%s): got %v err=%v, want %v", tc.name, got, err, tc.want)
		}
	}

	// Idempotent second revoke preserves UID when empty UID is passed and marks AlreadyRevoked=true.
	res2, err := d.RevokeMachine(ctx, "comp-1", "", "updated reason", "cli")
	if err != nil {
		t.Fatalf("second RevokeMachine: %v", err)
	}
	if !res2.AlreadyRevoked || res2.Record.MachineUID != "uid-comp-1" || res2.Record.Reason != "updated reason" {
		t.Fatalf("unexpected second revoke result: %+v", res2)
	}

	// Simulate restart reload via ListMachineRevocations.
	list, err := d.ListMachineRevocations(ctx)
	if err != nil || len(list) != 1 || list[0].MachineID != "comp-1" || list[0].MachineUID != "uid-comp-1" {
		t.Fatalf("ListMachineRevocations after restart: %+v err=%v", list, err)
	}

	// Unrevoke deletes ONLY the machine_revocations row — old credentials MUST stay permanently revoked!
	removed, err := d.UnrevokeMachine(ctx, "comp-1")
	if err != nil || !removed {
		t.Fatalf("UnrevokeMachine: removed=%v err=%v", removed, err)
	}
	if removedAgain, err := d.UnrevokeMachine(ctx, "comp-1"); err != nil || removedAgain {
		t.Fatalf("second UnrevokeMachine: removed=%v err=%v", removedAgain, err)
	}
	if ok, err := d.IsMachineRevoked(ctx, "comp-1", "uid-comp-1"); err != nil || ok {
		t.Fatalf("expected unrevoked machine not in blacklist, got %v err=%v", ok, err)
	}
	if tok, err := d.DeviceTokenByHash(ctx, "hash-link-comp-1"); err != nil || tok != nil {
		t.Fatalf("CRITICAL: unrevoke resurrected old link token: %+v err=%v", tok, err)
	}
	if p, err := d.PairTokenByHash(ctx, "pair-comp-1"); err != nil || p == nil || p.ExpiresAt.After(time.Now()) {
		t.Fatalf("CRITICAL: unrevoke resurrected old pair token: %+v err=%v", p, err)
	}
	if cc, err := d.ConnectorCredential(ctx, "comp-1"); err != nil || cc != nil {
		t.Fatalf("CRITICAL: unrevoke resurrected old connector credential: %+v err=%v", cc, err)
	}
	if err := d.VerifyShareAuthority(ctx, "mgr-1", shareRoute.Authority); err == nil {
		t.Fatal("CRITICAL: unrevoke resurrected retired share authority")
	}
	// Only AFTER unrevoke can ShareRouting issue a fresh active authority with a new generation.
	freshRoute, err := d.ShareRouting(ctx, "hub-1", "comp-1", "mgr-1")
	if err != nil {
		t.Fatalf("ShareRouting after unrevoke: %v", err)
	}
	if freshRoute.Authority.Generation == "" || freshRoute.Authority.Generation == shareRoute.Authority.Generation {
		t.Fatalf("expected fresh generation after unrevoke, got %q (old %q)", freshRoute.Authority.Generation, shareRoute.Authority.Generation)
	}
	if err := d.VerifyShareAuthority(ctx, "mgr-1", freshRoute.Authority); err != nil {
		t.Fatalf("VerifyShareAuthority(fresh after unrevoke): %v", err)
	}
}

func TestSanitizeOpenErrorRedactsMalformedDSN(t *testing.T) {
	_, err := Open(t.Context(), "postgres://admin:super-secret-pass@%zz:5432/persona", HubSet)
	if err == nil {
		t.Fatal("expected parse error for malformed DSN")
	}
	clean := SanitizeOpenError(err)
	if strings.Contains(clean.Error(), "super-secret-pass") || strings.Contains(clean.Error(), "%zz") {
		t.Fatalf("SanitizeOpenError leaked raw DSN: %v", clean)
	}
}
