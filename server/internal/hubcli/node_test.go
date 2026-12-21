package hubcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNodeCLIHelpAndUsageErrors(t *testing.T) {
	var out bytes.Buffer
	if err := nodeWithTarget(t.Context(), "hub ", []string{"--help"}, &out, nil); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	if !strings.Contains(out.String(), "node revoke <machine-id>") || !strings.Contains(out.String(), "node unrevoke <machine-id>") || !strings.Contains(out.String(), "node revoked") {
		t.Fatalf("unexpected help output:\n%s", out.String())
	}

	for _, args := range [][]string{
		{},
		{"bogus"},
		{"revoke"},
		{"revoke", "a", "b"},
		{"unrevoke"},
		{"revoked", "extra"},
	} {
		err := nodeWithTarget(t.Context(), "hub ", args, &bytes.Buffer{}, nil)
		var ue clitext.UsageError
		if !errors.As(err, &ue) {
			t.Fatalf("args %v: expected UsageError, got %v", args, err)
		}
	}
}

func TestNodeCLILiveLoopbackFlow(t *testing.T) {
	const wantToken = "master-secret-token"
	var gotMethod, gotPath, gotReason string
	now := time.Date(2026, 12, 20, 17, 5, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		gotMethod, gotPath = r.Method, r.URL.Path
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/cli/nodes/laptop-7/revoke":
			var req nodeRevokeRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotReason = req.Reason
			_ = json.NewEncoder(w).Encode(nodeRevokeResponse{
				OK: true,
				Revocation: nodeRevocationItem{
					MachineID:  "laptop-7",
					MachineUID: "uid-7",
					Reason:     req.Reason,
					RevokedBy:  "cli",
					RevokedAt:  now,
				},
				CredentialsRevoked: 1,
				ConnectorRevoked:   true,
				MembersNotified:    []wireids.HubID{"member-a"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/cli/nodes/revoked":
			_ = json.NewEncoder(w).Encode(nodeRevokedListResponse{
				Revoked: []nodeRevocationItem{{
					MachineID:  "laptop-7",
					MachineUID: "uid-7",
					Reason:     gotReason,
					RevokedBy:  "cli",
					RevokedAt:  now,
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/cli/nodes/laptop-7/unrevoke":
			_ = json.NewEncoder(w).Encode(nodeUnrevokeResponse{
				OK:              true,
				MachineID:       "laptop-7",
				Unrevoked:       true,
				RePairRequired:  true,
				MembersNotified: []wireids.HubID{"hub-m1"},
				MembersDeferred: []wireids.HubID{"hub-m2"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	target := &nodeCallTarget{baseURL: srv.URL, token: wantToken, transport: srv.Client().Transport}

	// Flag AFTER positional machine-id (`revoke laptop-7 --reason "compromised host"`).
	var out bytes.Buffer
	if err := nodeWithTarget(t.Context(), "hub ", []string{"revoke", "laptop-7", "--reason", "compromised host"}, &out, target); err != nil {
		t.Fatalf("node revoke failed: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/admin/cli/nodes/laptop-7/revoke" || gotReason != "compromised host" {
		t.Fatalf("unexpected revoke request: %s %s reason=%q", gotMethod, gotPath, gotReason)
	}
	if !strings.Contains(out.String(), "Revoked: laptop-7 (live)") || !strings.Contains(out.String(), "Credentials Revoked: 1 (connector: true)") {
		t.Fatalf("unexpected revoke output:\n%s", out.String())
	}

	// List revoked as JSON.
	out.Reset()
	if err := nodeWithTarget(t.Context(), "hub ", []string{"revoked", "--json"}, &out, target); err != nil {
		t.Fatalf("node revoked --json failed: %v", err)
	}
	var list nodeRevokedListResponse
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list.Revoked) != 1 || list.Revoked[0].MachineID != "laptop-7" {
		t.Fatalf("unexpected revoked json: %s (err=%v)", out.String(), err)
	}

	// Unrevoke prints member propagation summary too.
	out.Reset()
	if err := nodeWithTarget(t.Context(), "hub ", []string{"unrevoke", "laptop-7"}, &out, target); err != nil {
		t.Fatalf("node unrevoke failed: %v", err)
	}
	if !strings.Contains(out.String(), "Unrevoked: laptop-7 (live)") ||
		!strings.Contains(out.String(), "re-pair required") ||
		!strings.Contains(out.String(), "Members Notified: [hub-m1]") ||
		!strings.Contains(out.String(), "Members Deferred (sync on reconnect): [hub-m2]") {
		t.Fatalf("unexpected unrevoke output:\n%s", out.String())
	}

	// Reject malformed machine-id with control chars / whitespace / >128 bytes.
	for _, bad := range []string{"bad\x00id", "bad id", strings.Repeat("x", 129)} {
		out.Reset()
		if err := nodeWithTarget(t.Context(), "hub ", []string{"revoke", bad}, &out, target); err == nil {
			t.Fatalf("expected invalid machine_id %q rejected", bad)
		}
	}

	// Terminal output neutralizes control characters via clitext.Inert.
	out.Reset()
	formatNodeRevokedList(&out, nodeRevokedListResponse{
		Revoked: []nodeRevocationItem{{
			MachineID:  "mac-1",
			MachineUID: "uid-1",
			Reason:     "bad\x1b[31m\nfake",
			RevokedBy:  "admin\x07",
		}},
	})
	if strings.Contains(out.String(), "\x1b") || strings.Contains(out.String(), "\x07") || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("control chars not neutralized in output: %q", out.String())
	}
}

func TestNodeCLIOfflinePGFallback(t *testing.T) {
	dbURL := strings.TrimSpace(os.Getenv("PERSONA_TEST_DATABASE_URL"))
	if dbURL == "" {
		t.Skip("set PERSONA_TEST_DATABASE_URL to test offline direct PG fallback")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dbURL, db.HubSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer database.Close()

	mid := wireids.MachineID("offline-cli-node")
	aliasID := wireids.MachineID("offline-cli-alias")
	_, _ = database.UnrevokeMachine(ctx, mid)
	_, _ = database.UnrevokeMachine(ctx, aliasID)
	// Seed hub.machine_entries so offline CLI resolves machine_uid and revokes co-UID aliases too.
	entries := map[string]map[string]any{
		"assistant": {
			string(mid):     map[string]any{"info": map[string]any{"machine_uid": "uid-offline-77"}},
			string(aliasID): map[string]any{"info": map[string]any{"machine_uid": "uid-offline-77"}},
		},
	}
	if err := database.PutSetting(ctx, "hub.machine_entries", entries); err != nil {
		t.Fatalf("PutSetting(hub.machine_entries): %v", err)
	}
	if err := database.SaveConnectorCredential(ctx, db.ConnectorCredential{
		MachineID: string(mid), FP: "fp-off", Token: "tok-off", Version: "1.0",
	}); err != nil {
		t.Fatalf("seed connector credential: %v", err)
	}

	// Point baseURL at an unused closed loopback port so CLI falls back to direct PG.
	target := &nodeCallTarget{baseURL: "http://127.0.0.1:1", token: "tok", databaseURL: dbURL}

	// Malformed DSN must not leak secret credentials in error output.
	badTarget := &nodeCallTarget{baseURL: "http://127.0.0.1:1", token: "tok", databaseURL: "postgres://user:topsecret999@%zz:5432/db"}
	if err := nodeWithTarget(ctx, "hub ", []string{"revoked"}, &bytes.Buffer{}, badTarget); err == nil || strings.Contains(err.Error(), "topsecret999") {
		t.Fatalf("malformed DSN error = %v (must fail without echoing secret)", err)
	}

	longReason := strings.Repeat("r", 600)
	var out bytes.Buffer
	if err := nodeWithTarget(ctx, "hub ", []string{"revoke", string(mid), "--reason", longReason, "--json"}, &out, target); err != nil {
		t.Fatalf("offline revoke failed: %v", err)
	}
	var rev nodeRevokeResponse
	if err := json.Unmarshal(out.Bytes(), &rev); err != nil || !rev.Offline || !rev.ConnectorRevoked || rev.Revocation.MachineID != mid || rev.Revocation.MachineUID != "uid-offline-77" || len([]rune(rev.Revocation.Reason)) != 500 {
		t.Fatalf("unexpected offline revoke JSON: %s (err=%v)", out.String(), err)
	}
	if ok, err := database.IsMachineRevoked(ctx, aliasID, devicewire.NodeUID("uid-offline-77")); err != nil || !ok {
		t.Fatalf("expected co-UID alias revoked in PG: ok=%v err=%v", ok, err)
	}

	out.Reset()
	if err := nodeWithTarget(ctx, "hub ", []string{"revoked", "--json"}, &out, target); err != nil {
		t.Fatalf("offline revoked list failed: %v", err)
	}
	if !strings.Contains(out.String(), string(mid)) {
		t.Fatalf("expected %s in offline revoked list: %s", mid, out.String())
	}

	out.Reset()
	if err := nodeWithTarget(ctx, "hub ", []string{"unrevoke", string(mid), "--json"}, &out, target); err != nil {
		t.Fatalf("offline unrevoke failed: %v", err)
	}
	var unrev nodeUnrevokeResponse
	if err := json.Unmarshal(out.Bytes(), &unrev); err != nil || !unrev.Offline || !unrev.Unrevoked || !unrev.RePairRequired {
		t.Fatalf("unexpected offline unrevoke JSON: %s (err=%v)", out.String(), err)
	}
	// Old connector credential MUST remain permanently revoked!
	if cc, err := database.ConnectorCredential(ctx, string(mid)); err != nil || cc != nil {
		t.Fatalf("CRITICAL: offline unrevoke resurrected connector credential: %+v err=%v", cc, err)
	}
}
