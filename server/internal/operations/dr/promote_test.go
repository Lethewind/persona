package dr

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func generateTestECDSACert(t *testing.T, commonName string) (certPEM, keyPEM []byte, pin string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, link.Pin(leaf)
}

func TestDRPromoteAndUnquarantineFlagValidation(t *testing.T) {
	var out, errOut bytes.Buffer

	// 1. unquarantine refuses without --confirm.
	err := Run(t.Context(), []string{"unquarantine"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("expected --confirm refusal, got %v", err)
	}

	// 2. promote rejects conflicting TLS flags.
	keyPath := filepath.Join(t.TempDir(), "dr.key")
	if _, err := generateKeyFile(keyPath, false); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--archive", "/nonexistent", "--key-file", keyPath, "--promote-next-tls", "--tls-cert", "a", "--tls-key", "b"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--promote-next-tls") {
		t.Fatalf("expected TLS flag mutual-exclusion error, got %v", err)
	}

	// 3. uncertain resolve validates --seq and --state.
	err = Run(t.Context(), []string{"uncertain", "resolve", "--seq", "0", "--state", "discarded"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--seq") {
		t.Fatalf("expected --seq validation error, got %v", err)
	}
	err = Run(t.Context(), []string{"uncertain", "resolve", "--seq", "1", "--state", "bogus"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--state") {
		t.Fatalf("expected --state validation error, got %v", err)
	}

	// 4. Usage lists promote, uncertain, and unquarantine.
	out.Reset()
	if err := Run(t.Context(), []string{"--help"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"personad dr promote", "personad dr uncertain list", "personad dr uncertain resolve", "personad dr unquarantine"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("help missing %q: %s", want, out.String())
		}
	}

	// 5. `dr uncertain --help` prints usage and exits 0 (not UsageError).
	out.Reset()
	if err := Run(t.Context(), []string{"uncertain", "--help"}, &out, &errOut); err != nil {
		t.Fatalf("uncertain --help should succeed, got %v", err)
	}
	if !strings.Contains(out.String(), "personad dr uncertain list") {
		t.Fatalf("uncertain --help output missing list: %s", out.String())
	}

	// 6. --hub-url without --token (and invalid scheme / userinfo) rejected with secret redaction.
	err = Run(t.Context(), []string{"unquarantine", "--confirm", "--hub-url", "http://127.0.0.1:18660"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--hub-url and --token") {
		t.Fatalf("expected paired --hub-url/--token error, got %v", err)
	}
	const secretTok = "top-secret-hub-token-xyz"
	err = Run(t.Context(), []string{"unquarantine", "--confirm", "--hub-url", "http://admin:pass@127.0.0.1:18660", "--token", secretTok}, &out, &errOut)
	if err == nil || strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), "admin:pass") {
		t.Fatalf("expected sanitized userinfo error, got %v", err)
	}

	// 7. TLS security checks: symlink refusal, 0644 private key refusal, atomic installTLSPair rollback on cert rename failure.
	tlsTestDir := t.TempDir()
	certPEM, keyPEM, _ := generateTestECDSACert(t, "tls-sec")
	certPath := filepath.Join(tlsTestDir, "c.crt")
	keyPermPath := filepath.Join(tlsTestDir, "k.key")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPermPath, keyPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadAndVerifyTLSPair(certPath, keyPermPath); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected 0600 private key permission refusal, got %v", err)
	}
	symKey := filepath.Join(tlsTestDir, "sym.key")
	if err := os.Symlink(keyPermPath, symKey); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadAndVerifyTLSPair(certPath, symKey); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("expected symlink refusal in loadAndVerifyTLSPair, got %v", err)
	}

	// Atomic rollback test for installTLSPair: if hub.crt is a directory, rename fails and prior hub.key is restored.
	rbHome := t.TempDir()
	rbTLS := filepath.Join(rbHome, "tls")
	if err := os.MkdirAll(filepath.Join(rbTLS, "hub.crt"), 0o700); err != nil {
		t.Fatal(err)
	}
	priorKeyBytes := []byte("ORIGINAL-PRIOR-KEY-CONTENT")
	if err := os.WriteFile(filepath.Join(rbTLS, "hub.key"), priorKeyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installTLSPair(rbHome, certPEM, keyPEM); err == nil {
		t.Fatal("expected installTLSPair error when hub.crt destination is a directory")
	}
	gotKey, err := os.ReadFile(filepath.Join(rbTLS, "hub.key"))
	if err != nil || !bytes.Equal(gotKey, priorKeyBytes) {
		t.Fatalf("installTLSPair did not roll back hub.key on hub.crt rename failure: got=%q err=%v", string(gotKey), err)
	}
}

func TestDRPromoteUncertainAndUnquarantineRealPG(t *testing.T) {
	baseURL := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	if _, err := exec.LookPath("pg_dump"); err != nil {
		t.Skip("pg_dump not on PATH")
	}
	if _, err := exec.LookPath("pg_restore"); err != nil {
		t.Skip("pg_restore not on PATH")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	var rb [6]byte
	if _, err := rand.Read(rb[:]); err != nil {
		t.Fatal(err)
	}
	sfx := hex.EncodeToString(rb[:])
	srcHubName := "pdr_pr_shub_" + sfx
	srcMgrName := "pdr_pr_smgr_" + sfx
	dstHubName := "pdr_pr_dhub_" + sfx
	dstMgrName := "pdr_pr_dmgr_" + sfx

	srcHubURL := replaceDBName(t, baseURL, srcHubName)
	srcMgrURL := replaceDBName(t, baseURL, srcMgrName)
	dstHubURL := replaceDBName(t, baseURL, dstHubName)
	dstMgrURL := replaceDBName(t, baseURL, dstMgrName)

	srcHubT, err := backup.MakeTarget("hub", srcHubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	srcMgrT, err := backup.MakeTarget("manager", srcMgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	dstHubT, err := backup.MakeTarget("hub", dstHubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	dstMgrT, err := backup.MakeTarget("manager", dstMgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, pair := range []struct {
		t    backup.Target
		name string
	}{{srcHubT, srcHubName}, {srcMgrT, srcMgrName}} {
		if err := backup.CreateDatabase(ctx, pair.t, pair.name); err != nil {
			t.Fatal(err)
		}
	}
	var parkedHub, parkedMgr string
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		for _, pair := range []struct {
			t    backup.Target
			name string
		}{
			{srcHubT, srcHubName}, {srcMgrT, srcMgrName},
			{dstHubT, dstHubName}, {dstMgrT, dstMgrName},
			{dstHubT, parkedHub}, {dstMgrT, parkedMgr},
		} {
			if pair.name != "" {
				_ = backup.DropDatabase(cctx, pair.t, pair.name)
			}
		}
	})

	// 1. Seed pre-disaster source Hub and Manager DBs with active in-flight state.
	srcHubDB, err := db.Open(ctx, srcHubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	srcMgrDB, err := db.Open(ctx, srcMgrURL, db.ManagerSet)
	if err != nil {
		srcHubDB.Close()
		t.Fatal(err)
	}
	if err := srcHubDB.SaveMeshGroup(ctx, "hub-primary-1", "hub-primary-1", 5); err != nil {
		t.Fatal(err)
	}
	if err := srcHubDB.SaveBusIdentity(ctx, db.BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "hash-test-1"); err != nil {
		t.Fatal(err)
	}
	if err := srcHubDB.PutSetting(ctx, "hub.event_log", map[string]any{"seq": 42}); err != nil {
		t.Fatal(err)
	}
	hubConn, err := backup.Connect(ctx, srcHubT, srcHubName, "dr-promote-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubConn.Exec(ctx, `UPDATE bus_identities SET bus_epoch = 3, writer_epoch = 2 WHERE id = 'assistant'`); err != nil {
		_ = hubConn.Close(ctx)
		t.Fatal(err)
	}
	_ = hubConn.Close(ctx)

	mgrConn, err := backup.Connect(ctx, srcMgrT, srcMgrName, "dr-promote-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO manager_writer_leases (lease_key, epoch, holder, token, acquired_at, expires_at, released, updated_at)
		VALUES ('assistant.writer_lease', 4, 'old-mgr', 'tok-old', now(), now() + interval '1 hour', false, now())
		ON CONFLICT (lease_key) DO UPDATE SET epoch = 4, released = false`); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if err := srcMgrDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "pre-disaster-push-1", Kind: "push", Body: []byte(`{"id":"pre-disaster-push-1","title":"old"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if err := srcMgrDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "pre-disaster-bc-1", Kind: "broadcast", Body: []byte(`{"type":"delta","conversation":"c1"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := srcMgrDB.ClaimSend(ctx, "pre-disaster-send-1", "m1", "s1"); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO extension_schedules (extension, contribution, installed_at, trigger, next_due, paused_at, run_id, run_due, attempt, lease_token, lease_until, started_at)
		VALUES ('ext1', 'job1', now(), '0 * * * *', now(), NULL, 'run-1', now(), 1, 'lease-tok-1', now() + interval '5 minutes', now())`); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}

	// Runtime artifacts including tls/hub.{crt,key} AND tls/hub.next.{crt,key}.
	srcHome := t.TempDir()
	hubKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	mgrKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(srcHome, "secret.key"), hubKey); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcHome, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(srcHome, "managers", "assistant", "secret.key"), mgrKey); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, "hub.json"), []byte(`{"database_url":"`+srcHubURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, "managers", "assistant", "manager.json"), []byte(`{"database_url":"`+srcMgrURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO sealing_key (one, fingerprint) VALUES (true, $1) ON CONFLICT (one) DO UPDATE SET fingerprint = EXCLUDED.fingerprint`, secretkey.Fingerprint(mgrKey)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	_ = mgrConn.Close(ctx)

	curCert, curKey, _ := generateTestECDSACert(t, "current-hub")
	nextCert, nextKey, nextPin := generateTestECDSACert(t, "next-dr-hub")
	tlsDir := filepath.Join(srcHome, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.crt"), curCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.key"), curKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.next.crt"), nextCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.next.key"), nextKey, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Take encrypted online backup via CLI.
	workDir := t.TempDir()
	drKeyPath := filepath.Join(workDir, "dr.key")
	if _, err := generateKeyFile(drKeyPath, false); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(workDir, "dr.psdr")
	var out, errOut bytes.Buffer
	if err := Run(ctx, []string{
		"backup", "--output", archivePath, "--key-file", drKeyPath,
		"--home", srcHome, "--database-url", srcHubURL, "--manager-database-url", srcMgrURL, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr backup failed: %v stderr=%s", err, errOut.String())
	}
	srcHubDB.Close()
	srcMgrDB.Close()

	// 3. Run `personad dr promote --promote-next-tls` onto fresh DR target databases + fresh DR home.
	drHome := t.TempDir()
	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{
		"promote", "--archive", archivePath, "--key-file", drKeyPath,
		"--home", drHome, "--database-url", dstHubURL, "--manager-database-url", dstMgrURL,
		"--self-hub-id", "hub-primary-1", "--operator", "ops-1", "--promote-next-tls", "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr promote failed: %v stderr=%s", err, errOut.String())
	}
	var pRes promoteResult
	if err := json.Unmarshal(out.Bytes(), &pRes); err != nil {
		t.Fatalf("decode promote output: %v raw=%s", err, out.String())
	}
	parkedHub, parkedMgr = pRes.PreviousHubDB, pRes.PreviousManagerDB
	if !pRes.QuarantineActive || pRes.Hub.MeshTerm != 105 || pRes.Hub.MaxBusEpoch != 103 || pRes.Hub.MaxWriterEpoch != 102 {
		t.Fatalf("unexpected hub promote result: %+v", pRes.Hub)
	}
	if pRes.Manager == nil || pRes.Manager.LeaseEpoch != 104 || pRes.Manager.OutboxMoved != 2 || pRes.UnresolvedUncertain < 4 {
		t.Fatalf("unexpected manager promote result: %+v unresolved=%d", pRes.Manager, pRes.UnresolvedUncertain)
	}
	if !pRes.TLSPromotedFromNext || pRes.TLSPin != nextPin {
		t.Fatalf("expected TLS promoted from hub.next with pin %s, got promoted=%t pin=%s", nextPin, pRes.TLSPromotedFromNext, pRes.TLSPin)
	}
	if _, err := os.Stat(filepath.Join(drHome, "tls", "hub.next.crt")); !os.IsNotExist(err) {
		t.Fatal("consumed hub.next.crt should have been removed after promotion")
	}
	_, _, livePin, err := loadAndVerifyTLSPair(filepath.Join(drHome, "tls", "hub.crt"), filepath.Join(drHome, "tls", "hub.key"))
	if err != nil || livePin != nextPin {
		t.Fatalf("promoted tls/hub.{crt,key} pin mismatch: pin=%s want=%s err=%v", livePin, nextPin, err)
	}

	// Verify manager_outbox has ZERO pre-disaster items left to replay.
	dstMgrDB, err := db.Open(ctx, dstMgrURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	outboxCount, err := dstMgrDB.OutboxCount(ctx)
	if err != nil || outboxCount != 0 {
		dstMgrDB.Close()
		t.Fatalf("promoted manager_outbox must have 0 items, got %d (err=%v)", outboxCount, err)
	}
	dstMgrDB.Close()

	// 4. Read-only `dr status` works while quarantined.
	out.Reset()
	if err := Run(ctx, []string{"status", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr status while quarantined failed: %v", err)
	}
	var stRep drStatusReport
	if err := json.Unmarshal(out.Bytes(), &stRep); err != nil {
		t.Fatal(err)
	}
	if !stRep.Hub.Quarantine.Active || stRep.Manager == nil || !stRep.Manager.Quarantine.Active || stRep.Manager.UnresolvedUncertain != pRes.UnresolvedUncertain {
		t.Fatalf("unexpected dr status while quarantined: %+v", stRep)
	}

	// 5. `dr unquarantine --confirm` refuses while unresolved uncertain side effects remain.
	out.Reset()
	err = Run(ctx, []string{"unquarantine", "--confirm", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "unresolved uncertain") {
		t.Fatalf("expected unresolved uncertain refusal, got %v", err)
	}

	// 6. List and resolve all uncertain side effects via CLI.
	out.Reset()
	if err := Run(ctx, []string{"uncertain", "list", "--state", "uncertain", "--manager-database-url", dstMgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr uncertain list failed: %v", err)
	}
	var listRes uncertainListResult
	if err := json.Unmarshal(out.Bytes(), &listRes); err != nil || len(listRes.Items) == 0 {
		t.Fatalf("unexpected uncertain list: %+v err=%v", listRes, err)
	}
	for _, it := range listRes.Items {
		out.Reset()
		if err := Run(ctx, []string{
			"uncertain", "resolve", "--seq", formatInt64(it.Seq), "--state", "discarded",
			"--operator", "ops-1", "--note", "verified not sent", "--manager-database-url", dstMgrURL, "--json",
		}, &out, &errOut); err != nil {
			t.Fatalf("resolve seq=%d failed: %v", it.Seq, err)
		}
	}

	// 7. Unquarantine with --confirm + --hub-url hot-notification succeeds cleanly.
	const hubToken = "dr-test-secret-master-token"
	var hubNotified atomic.Int64
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/cli/dr/unquarantine" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+hubToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		hubNotified.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer hubSrv.Close()

	out.Reset()
	if err := Run(ctx, []string{
		"unquarantine", "--confirm", "--operator", "ops-1",
		"--database-url", dstHubURL, "--manager-database-url", dstMgrURL,
		"--hub-url", hubSrv.URL, "--token", hubToken, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr unquarantine failed: %v", err)
	}
	var uRes unquarantineResult
	if err := json.Unmarshal(out.Bytes(), &uRes); err != nil {
		t.Fatal(err)
	}
	if !uRes.HubCleared || !uRes.ManagerCleared || !uRes.HubNotified || hubNotified.Load() != 1 {
		t.Fatalf("unexpected unquarantine result: %+v notified=%d", uRes, hubNotified.Load())
	}

	// Verify both DBs are unquarantined and post-recovery writes work with 0 pre-disaster outbox replays.
	dstHubDB, err := db.Open(ctx, dstHubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer dstHubDB.Close()
	hubQ, err := dstHubDB.GetDRQuarantineFor(ctx, "hub")
	if err != nil || hubQ.Active {
		t.Fatalf("hub quarantine still active after unquarantine: %+v err=%v", hubQ, err)
	}

	// 8. Verify self_fenced guard: unquarantine refuses without --force-self-fenced and succeeds with it.
	if err := dstHubDB.SetDRQuarantineFor(ctx, "hub", db.DRQuarantine{
		Active: true, Cause: db.DRQuarantineCauseSelfFenced, LocalTerm: 105, ObservedTerm: 205, ObservedFrom: "hub-peer", Reason: "observed_higher_term_same_hub_id",
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = Run(ctx, []string{"unquarantine", "--confirm", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--force-self-fenced") {
		t.Fatalf("expected --force-self-fenced refusal, got %v", err)
	}
	out.Reset()
	if err := Run(ctx, []string{"unquarantine", "--confirm", "--force-self-fenced", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("unquarantine --force-self-fenced failed: %v", err)
	}
	hubQ, err = dstHubDB.GetDRQuarantineFor(ctx, "hub")
	if err != nil || hubQ.Active {
		t.Fatalf("hub quarantine still active after --force-self-fenced: %+v err=%v", hubQ, err)
	}

	// 9. Target isolation & ?dbname= URL regression:
	// Point default PERSONA_HOME to a sentinel home with a live hub.json; running promote & unquarantine
	// with explicit --database-url (and ?dbname= query param) WITHOUT --home must neither overwrite
	// sentinel home files nor notify the sentinel home's hub!
	sentinelHome := t.TempDir()
	var sentinelHubHits atomic.Int64
	sentinelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentinelHubHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sentinelSrv.Close()
	sentinelAddr := strings.TrimPrefix(sentinelSrv.URL, "http://")
	if err := os.WriteFile(filepath.Join(sentinelHome, "hub.json"), []byte(`{"listen":"`+sentinelAddr+`","token":"sentinel-tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sentinelSecret := []byte("DO-NOT-TOUCH-DEFAULT-HOME-SECRET")
	if err := os.WriteFile(filepath.Join(sentinelHome, "secret.key"), sentinelSecret, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", sentinelHome)

	// Create a combined single-DB target and promote using a ?dbname= query URL without --home.
	qHubName := "dr_qparam_hub_" + sfx
	qMgrName := "dr_qparam_mgr_" + sfx
	for _, name := range []string{qHubName, qMgrName} {
		if err := backup.CreateDatabase(ctx, srcHubT, name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		dbName := name
		t.Cleanup(func() { _ = backup.DropDatabase(context.Background(), srcHubT, dbName) })
	}
	qHubBase, err := backup.WithDatabase(baseURL, "other_ignored_path")
	if err != nil {
		t.Fatal(err)
	}
	qu, err := url.Parse(qHubBase)
	if err != nil {
		t.Fatal(err)
	}
	qq := qu.Query()
	qq.Set("dbname", qHubName)
	qu.RawQuery = qq.Encode()
	qHubURL := qu.String()
	qMgrURL, err := backup.WithDatabase(baseURL, qMgrName)
	if err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := Run(ctx, []string{
		"promote", "--archive", archivePath, "--key-file", drKeyPath,
		"--database-url", qHubURL, "--manager-database-url", qMgrURL,
		"--self-hub-id", "hub-qparam-1", "--operator", "ops-q", "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("promote with ?dbname= URL failed: %v stderr=%s", err, errOut.String())
	}
	// Verify sentinel PERSONA_HOME secret.key was NOT overwritten.
	gotSentinel, err := os.ReadFile(filepath.Join(sentinelHome, "secret.key"))
	if err != nil || !bytes.Equal(gotSentinel, sentinelSecret) {
		t.Fatalf("promote without --home overwrote default PERSONA_HOME secret.key: got=%q err=%v", string(gotSentinel), err)
	}
	// Run unquarantine with --database-url WITHOUT --home and verify sentinel Hub was NOT notified.
	out.Reset()
	if err := Run(ctx, []string{
		"unquarantine", "--confirm", "--force-unresolved",
		"--database-url", qHubURL, "--manager-database-url", qMgrURL, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("unquarantine with ?dbname= URL failed: %v stderr=%s", err, errOut.String())
	}
	if sentinelHubHits.Load() != 0 {
		t.Fatalf("unquarantine without --home must NOT notify default PERSONA_HOME hub; hits=%d", sentinelHubHits.Load())
	}

	// 10. Combined single-DB `dr status --database-url <combined_db>` reports both Hub and Manager parts.
	combName := "dr_combined_" + sfx
	if err := backup.CreateDatabase(ctx, srcHubT, combName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backup.DropDatabase(context.Background(), srcHubT, combName) })
	combURL, err := backup.WithDatabase(baseURL, combName)
	if err != nil {
		t.Fatal(err)
	}
	combDB, err := db.Open(ctx, combURL, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := combDB.PromoteManagerDBTx(ctx, "dr-comb-1", "ops", "dr_promote", time.Now().UTC()); err != nil {
		combDB.Close()
		t.Fatal(err)
	}
	if _, err := combDB.PromoteHubDBTx(ctx, "dr-comb-1", "hub-comb-1", "ops", "dr_promote", ""); err != nil {
		combDB.Close()
		t.Fatal(err)
	}
	combDB.Close()

	out.Reset()
	if err := Run(ctx, []string{"status", "--database-url", combURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr status on combined DB failed: %v stderr=%s", err, errOut.String())
	}
	var combStatus drStatusReport
	if err := json.Unmarshal(out.Bytes(), &combStatus); err != nil {
		t.Fatal(err)
	}
	if !combStatus.Hub.Quarantine.Active || combStatus.Manager == nil || !combStatus.Manager.Quarantine.Active {
		t.Fatalf("combined DB status must report both Hub and Manager quarantine: %+v", combStatus)
	}
}

func formatInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
