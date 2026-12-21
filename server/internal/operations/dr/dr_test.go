package dr

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func TestPSDR0001CryptoRoundTripAndAdversarialTamper(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "dr.key")
	fp, err := generateKeyFile(keyPath, false)
	if err != nil {
		t.Fatalf("generateKeyFile: %v", err)
	}
	if len(fp) != 32 {
		t.Fatalf("fingerprint %q len=%d, want 32 hex chars", fp, len(fp))
	}
	if _, err := generateKeyFile(keyPath, false); err == nil {
		t.Fatal("expected overwrite refusal without --force")
	}
	if _, err := generateKeyFile(keyPath, true); err != nil {
		t.Fatalf("generateKeyFile --force: %v", err)
	}

	otherKeyPath := filepath.Join(dir, "other.key")
	if _, err := generateKeyFile(otherKeyPath, false); err != nil {
		t.Fatal(err)
	}

	const passEnv = "PERSONA_DR_TEST_PASS_1"
	const wrongPassEnv = "PERSONA_DR_TEST_PASS_WRONG"
	t.Setenv(passEnv, "correct-horse-battery-staple-dr")
	t.Setenv(wrongPassEnv, "wrong-passphrase-value")

	// Test key-file (HKDF-SHA256) and passphrase-env (Argon2id) across boundary chunk lengths.
	specs := []struct {
		name      string
		spec      keySpec
		wrongSpec keySpec
		mismatch  keySpec
	}{
		{
			name:      "key-file",
			spec:      keySpec{keyFile: keyPath},
			wrongSpec: keySpec{keyFile: otherKeyPath},
			mismatch:  keySpec{passphraseEnv: passEnv},
		},
		{
			name:      "passphrase-env",
			spec:      keySpec{passphraseEnv: passEnv},
			wrongSpec: keySpec{passphraseEnv: wrongPassEnv},
			mismatch:  keySpec{keyFile: keyPath},
		},
	}

	const chunkSz uint32 = 4096
	sizes := []int{0, 1, 4096, 8192, 10000}

	for _, s := range specs {
		t.Run(s.name, func(t *testing.T) {
			for _, sz := range sizes {
				plain := make([]byte, sz)
				if _, err := rand.Read(plain); err != nil {
					t.Fatal(err)
				}
				var enc bytes.Buffer
				nEnc, err := encryptStream(&enc, bytes.NewReader(plain), s.spec, chunkSz)
				if err != nil || nEnc != int64(sz) {
					t.Fatalf("size=%d encryptStream: n=%d err=%v", sz, nEnc, err)
				}
				var dec bytes.Buffer
				nDec, err := decryptStream(&dec, bytes.NewReader(enc.Bytes()), s.spec)
				if err != nil || nDec != int64(sz) || !bytes.Equal(dec.Bytes(), plain) {
					t.Fatalf("size=%d decryptStream mismatch: n=%d err=%v", sz, nDec, err)
				}
			}

			// Multi-chunk fixture for adversarial tamper cases (3 chunks: 4096 + 4096 + 500).
			plain := make([]byte, 2*int(chunkSz)+500)
			if _, err := rand.Read(plain); err != nil {
				t.Fatal(err)
			}
			var encBuf bytes.Buffer
			if _, err := encryptStream(&encBuf, bytes.NewReader(plain), s.spec, chunkSz); err != nil {
				t.Fatal(err)
			}
			ciphertext := encBuf.Bytes()

			// 1. Wrong key / wrong passphrase.
			if _, err := decryptStream(io.Discard, bytes.NewReader(ciphertext), s.wrongSpec); err == nil {
				t.Fatal("wrong key/passphrase accepted")
			}
			// 2. KDF mismatch.
			if _, err := decryptStream(io.Discard, bytes.NewReader(ciphertext), s.mismatch); err == nil {
				t.Fatal("mismatched KDF accepted")
			}
			// 3. 1-byte flip in header (magic, version, salt, baseNonce).
			for _, offset := range []int{0, 8, 28, 44} {
				bad := append([]byte(nil), ciphertext...)
				bad[offset] ^= 0x01
				if _, err := decryptStream(io.Discard, bytes.NewReader(bad), s.spec); err == nil {
					t.Fatalf("header flip at offset %d accepted", offset)
				}
			}
			// 4. 1-byte flip in chunk body and GCM tag.
			for _, offset := range []int{headerSize, headerSize + 5, headerSize + 200, len(ciphertext) - 1} {
				bad := append([]byte(nil), ciphertext...)
				bad[offset] ^= 0x80
				if _, err := decryptStream(io.Discard, bytes.NewReader(bad), s.spec); err == nil {
					t.Fatalf("body flip at offset %d accepted", offset)
				}
			}
			// 5. Truncation: inside header, mid-chunk, and at exact chunk-0 boundary.
			chunk0Len := 5 + int(binary.BigEndian.Uint32(ciphertext[headerSize+1:headerSize+5]))
			for _, cut := range []int{20, headerSize, headerSize + 100, headerSize + chunk0Len} {
				if _, err := decryptStream(io.Discard, bytes.NewReader(ciphertext[:cut]), s.spec); err == nil {
					t.Fatalf("truncation at %d accepted", cut)
				}
			}
			// 6. Chunk swap / reorder (swap chunk 0 and chunk 1).
			chunk1Start := headerSize + chunk0Len
			chunk1Len := 5 + int(binary.BigEndian.Uint32(ciphertext[chunk1Start+1:chunk1Start+5]))
			swapped := make([]byte, 0, len(ciphertext))
			swapped = append(swapped, ciphertext[:headerSize]...)
			swapped = append(swapped, ciphertext[chunk1Start:chunk1Start+chunk1Len]...)
			swapped = append(swapped, ciphertext[headerSize:chunk1Start]...)
			swapped = append(swapped, ciphertext[chunk1Start+chunk1Len:]...)
			if _, err := decryptStream(io.Discard, bytes.NewReader(swapped), s.spec); err == nil {
				t.Fatal("reordered chunks accepted")
			}
			// 7. Trailing garbage after final chunk.
			trailing := append(append([]byte(nil), ciphertext...), 0x00)
			if _, err := decryptStream(io.Discard, bytes.NewReader(trailing), s.spec); err == nil {
				t.Fatal("trailing garbage after final chunk accepted")
			}
		})
	}

	// World-readable key file must be rejected.
	looseKey := filepath.Join(dir, "loose.key")
	if _, err := generateKeyFile(looseKey, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(looseKey, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := encryptStream(io.Discard, bytes.NewReader([]byte("x")), keySpec{keyFile: looseKey}, chunkSz); err == nil {
		t.Fatal("world-readable key file accepted")
	}
}

func TestCLIHelpAndRedaction(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := Run(t.Context(), []string{"-h"}, &out, &errOut); err != nil {
		t.Fatalf("dr -h: %v", err)
	}
	if !strings.Contains(out.String(), "personad dr keygen") || errOut.Len() != 0 {
		t.Fatalf("unexpected help output: stdout=%q stderr=%q", out.String(), errOut.String())
	}
	if err := Run(t.Context(), []string{"bogus"}, &out, &errOut); err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
	redacted := backup.RedactTarget("failed postgres://user:supersecret@127.0.0.1:5432/db password=supersecret pass=my-pass", nil, "my-pass")
	if strings.Contains(redacted, "supersecret") || strings.Contains(redacted, "my-pass") {
		t.Fatalf("secret leaked in redacted text: %q", redacted)
	}
}

func TestDRBackupVerifyAndStatusRealPG(t *testing.T) {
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

	var randBytes [6]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(randBytes[:])
	hubDBName := "pdr_it_hub_" + suffix
	mgrDBName := "pdr_it_mgr_" + suffix
	hubURL := replaceDBName(t, baseURL, hubDBName)
	mgrURL := replaceDBName(t, baseURL, mgrDBName)

	hubTarget, err := backup.MakeTarget("hub", hubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	mgrTarget, err := backup.MakeTarget("manager", mgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.CreateDatabase(ctx, hubTarget, hubDBName); err != nil {
		t.Fatal(err)
	}
	if err := backup.CreateDatabase(ctx, mgrTarget, mgrDBName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanCancel()
		_ = backup.DropDatabase(cleanCtx, hubTarget, hubDBName)
		_ = backup.DropDatabase(cleanCtx, mgrTarget, mgrDBName)
	})

	// Migrate Hub and Manager databases cleanly.
	hubDB, err := db.Open(ctx, hubURL, db.HubSet)
	if err != nil {
		t.Fatalf("open hub DB: %v", err)
	}
	defer hubDB.Close()
	mgrDB, err := db.Open(ctx, mgrURL, db.ManagerSet)
	if err != nil {
		t.Fatalf("open manager DB: %v", err)
	}
	defer mgrDB.Close()

	// Seed realistic runtime home directory (hub.json, manager.json, secret.keys, tls cert/key, WAL dir).
	home := t.TempDir()
	hubKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	mgrKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	mgrKeyFP := secretkey.Fingerprint(mgrKey)
	if err := secretkey.WriteKeys(filepath.Join(home, "secret.key"), hubKey); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(home, "managers", "assistant", "secret.key"), mgrKey); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"database_url":"`+hubURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "managers", "assistant", "manager.json"), []byte(`{"database_url":"`+mgrURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tls", "hub.crt"), []byte("-----BEGIN CERTIFICATE-----\ntest\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tls", "hub.key"), []byte("private-key-material-must-never-leak"), 0o600); err != nil {
		t.Fatal(err)
	}
	walDir := filepath.Join(t.TempDir(), "wal")
	if err := os.MkdirAll(walDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(walDir, "000000010000000000000001"), []byte("wal-segment-1"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Populate Hub and Manager tables (including sealing_key and conversation_histories.tail_seq).
	if err := hubDB.SaveMeshGroup(ctx, "hub-1", "hub-1", 9); err != nil {
		t.Fatal(err)
	}
	if err := hubDB.SaveBusIdentity(ctx, db.BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "hash-dr-1"); err != nil {
		t.Fatal(err)
	}
	if err := hubDB.QueryRow(ctx, `INSERT INTO hub_push_sent (push_id, at, level, manager, outcome)
		VALUES ('p-dr-1', now(), 'alert', 'assistant', 'accepted') RETURNING id`).Scan(new(int64)); err != nil {
		t.Fatal(err)
	}
	if err := mgrDB.QueryRow(ctx, `INSERT INTO sealing_key (one, fingerprint) VALUES (true, $1) RETURNING fingerprint`, mgrKeyFP).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	if err := mgrDB.QueryRow(ctx, `INSERT INTO todos (id, title) VALUES ('todo-dr-1', 'Test DR Todo') RETURNING id`).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	if err := mgrDB.QueryRow(ctx, `INSERT INTO conversation_histories (machine_id, session_id, history, revision, tail_seq)
		VALUES ('m1', 's1', 'hist-1', 2, 23) RETURNING revision`).Scan(new(int64)); err != nil {
		t.Fatal(err)
	}

	// 1. Keygen via CLI (verify raw key material never appears on stdout).
	outDir := t.TempDir()
	drKeyPath := filepath.Join(outDir, "backup.key")
	var stdout, stderr bytes.Buffer
	if err := Run(ctx, []string{"keygen", "--output", drKeyPath}, &stdout, &stderr); err != nil {
		t.Fatalf("dr keygen: %v (stderr=%s)", err, stderr.String())
	}
	rawDRKey, err := secretkey.ReadKey(drKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), hex.EncodeToString(rawDRKey)) {
		t.Fatal("raw DR key printed to stdout")
	}

	// 2. Online backup while active connections stay open on both DBs (key-file + WAL archive dir).
	archiveKeyFile := filepath.Join(outDir, "online-keyfile.psdr")
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"backup",
		"--home", home,
		"--output", archiveKeyFile,
		"--key-file", drKeyPath,
		"--wal-archive-dir", walDir,
		"--json",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("dr backup (key-file): %v (stderr=%s)", err, stderr.String())
	}
	if strings.Contains(stdout.String(), "private-key-material") || strings.Contains(stderr.String(), "private-key-material") {
		t.Fatal("TLS private key leaked to backup output")
	}
	var bRes backupResult
	if err := json.Unmarshal(stdout.Bytes(), &bRes); err != nil {
		t.Fatalf("decode backup JSON: %v (%s)", err, stdout.String())
	}
	if bRes.WALFileCount != 1 || bRes.ManagerTailSeq != 23 || len(bRes.Databases) != 2 {
		t.Fatalf("unexpected backup result: %+v", bRes)
	}

	// 3. Also test passphrase-env online backup.
	const passEnv = "PERSONA_DR_IT_PASS"
	t.Setenv(passEnv, "super-secret-dr-passphrase-123")
	archivePass := filepath.Join(outDir, "online-pass.psdr")
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"backup",
		"--home", home,
		"--output", archivePass,
		"--passphrase-env", passEnv,
		"--json",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("dr backup (passphrase-env): %v (stderr=%s)", err, stderr.String())
	}

	// 4. Isolated zero-side-effect verify with --record-drill on both archives.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{
			name: "key-file",
			args: []string{"verify", "--home", home, "--archive", archiveKeyFile, "--key-file", drKeyPath, "--record-drill", "--operator", "drill-bot", "--json"},
		},
		{
			name: "passphrase-env",
			args: []string{"verify", "--home", home, "--archive", archivePass, "--passphrase-env", passEnv, "--json"},
		},
	} {
		t.Run("verify-"+tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			if err := Run(ctx, tc.args, &stdout, &stderr); err != nil {
				t.Fatalf("dr verify (%s): %v (stderr=%s)", tc.name, err, stderr.String())
			}
			var vRes verifyResult
			if err := json.Unmarshal(stdout.Bytes(), &vRes); err != nil {
				t.Fatalf("decode verify JSON: %v", err)
			}
			if !vRes.TableCountsOK || !vRes.SealingKeyOK || len(vRes.Databases) != 2 {
				t.Fatalf("unexpected verify result: %+v", vRes)
			}
			assertNoVerifyTempDBs(t, ctx, hubTarget)
		})
	}

	// 5. Read-only `dr status --json` must report drill freshness & recent verify event with JSON object detail (not base64).
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{"status", "--home", home, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("dr status: %v", err)
	}
	if !strings.Contains(stdout.String(), `"archive_sha256"`) {
		t.Fatalf("dr status --json did not render event detail as JSON object: %s", stdout.String())
	}
	var stReport drStatusReport
	if err := json.Unmarshal(stdout.Bytes(), &stReport); err != nil {
		t.Fatalf("decode status JSON: %v (%s)", err, stdout.String())
	}
	if !stReport.Hub.SchemaReady || stReport.Hub.Quarantine.Active || stReport.Hub.LatestVerifyAt.IsZero() || len(stReport.Hub.RecentEvents) == 0 {
		t.Fatalf("unexpected hub status: %+v", stReport.Hub)
	}
	if stReport.Manager == nil || !stReport.Manager.SchemaReady || stReport.Manager.LatestVerifyAt.IsZero() {
		t.Fatalf("unexpected manager status: %+v", stReport.Manager)
	}

	// 5b. P0 isolation: passing --database-url WITHOUT --manager-database-url MUST NOT read live/bundled manager.json.
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"verify", "--home", home, "--database-url", hubURL, "--archive", archiveKeyFile, "--key-file", drKeyPath,
	}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "pass --manager-database-url") {
		t.Fatalf("verify dual archive with hub-only --database-url = %v, want manager URL requirement", err)
	}

	// 5c. Hub-only backup + verify --record-drill against --home (which has manager.json) must ONLY write Hub verify event.
	mgrEventsBefore, err := mgrDB.ListDREvents(ctx, db.DREventKindVerify, 50)
	if err != nil {
		t.Fatal(err)
	}
	hubOnlyArchive := filepath.Join(outDir, "hub-only.psdr")
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"backup", "--home", home, "--database-url", hubURL, "--output", hubOnlyArchive, "--key-file", drKeyPath, "--json",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("hub-only dr backup: %v (stderr=%s)", err, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"verify", "--home", home, "--archive", hubOnlyArchive, "--key-file", drKeyPath, "--record-drill", "--operator", "hub-only-drill", "--json",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("hub-only dr verify: %v (stderr=%s)", err, stderr.String())
	}
	mgrEventsAfter, err := mgrDB.ListDREvents(ctx, db.DREventKindVerify, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(mgrEventsAfter) != len(mgrEventsBefore) {
		t.Fatalf("hub-only verify --record-drill wrote unexpected manager event: before=%d after=%d", len(mgrEventsBefore), len(mgrEventsAfter))
	}

	// 5d. Swapped Hub/Manager URLs and uninitialized empty DB must be rejected by dr backup.
	if err := Run(ctx, []string{
		"backup", "--database-url", mgrURL, "--manager-database-url", hubURL,
		"--output", filepath.Join(outDir, "swapped.psdr"), "--key-file", drKeyPath,
	}, &stdout, &stderr); err == nil {
		t.Fatal("swapped Hub/Manager URLs accepted by dr backup")
	}
	emptyDBName := "pdr_it_empty_" + suffix
	emptyURL := replaceDBName(t, baseURL, emptyDBName)
	if err := backup.CreateDatabase(ctx, hubTarget, emptyDBName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanCancel()
		_ = backup.DropDatabase(cleanCtx, hubTarget, emptyDBName)
	})
	if err := Run(ctx, []string{
		"backup", "--database-url", emptyURL,
		"--output", filepath.Join(outDir, "empty.psdr"), "--key-file", drKeyPath,
	}, &stdout, &stderr); err == nil {
		t.Fatal("uninitialized empty DB accepted by dr backup")
	}

	// 5e. Manager sealing_key / BackupSealedValues / corrupt secret.key.prev verification checks.
	sealedVal, err := secretkey.SealWithAAD(mgrKey, "top-secret-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgrDB.QueryRow(ctx, `INSERT INTO connector_secrets (connector, sealed) VALUES ('dr-test-conn', $1) RETURNING connector`, sealedVal).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	// Backup WITH a corrupt secret.key.prev must fail verify even though sealing_key matches primary secret.key.
	prevPath := secretkey.PrevPath(filepath.Join(home, "managers", "assistant", "secret.key"))
	if err := os.WriteFile(prevPath, []byte("short-corrupt-prev"), 0o600); err != nil {
		t.Fatal(err)
	}
	badPrevArchive := filepath.Join(outDir, "bad-prev.psdr")
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"backup", "--home", home, "--output", badPrevArchive, "--key-file", drKeyPath,
	}, &stdout, &stderr); err != nil {
		t.Fatalf("backup with corrupt prev: %v", err)
	}
	_ = os.Remove(prevPath)
	if err := Run(ctx, []string{
		"verify", "--home", home, "--archive", badPrevArchive, "--key-file", drKeyPath,
	}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "secret.key.prev") {
		t.Fatalf("verify with corrupt secret.key.prev = %v, want error mentioning secret.key.prev", err)
	}
	assertNoVerifyTempDBs(t, ctx, hubTarget)

	// Missing manager secret.key when Manager DB has sealed values (and no sealing_key row) must FAIL verify.
	if err := mgrDB.QueryRow(ctx, `DELETE FROM sealing_key RETURNING fingerprint`).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	noKeyArchive := filepath.Join(outDir, "no-mgr-key.psdr")
	stdout.Reset()
	stderr.Reset()
	if err := Run(ctx, []string{
		"backup", "--home", t.TempDir(), "--database-url", hubURL, "--manager-database-url", mgrURL,
		"--output", noKeyArchive, "--key-file", drKeyPath,
	}, &stdout, &stderr); err != nil {
		t.Fatalf("backup without manager secret.key: %v", err)
	}
	if err := Run(ctx, []string{
		"verify", "--database-url", hubURL, "--manager-database-url", mgrURL,
		"--archive", noKeyArchive, "--key-file", drKeyPath,
	}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "no bundled manager secret.key") {
		t.Fatalf("verify sealed DB without manager secret.key = %v, want missing secret.key error", err)
	}
	assertNoVerifyTempDBs(t, ctx, hubTarget)

	// 6. Tampered watermark tests (row count mismatch AND tail_seq mismatch) must FAIL verify AND clean up temp DBs!
	for _, tamper := range []struct {
		name   string
		mutate func(*drManifest)
		want   string
	}{
		{
			name: "row-count-off-by-one",
			mutate: func(m *drManifest) {
				m.Manager.Watermark.TableRows["todos"]++
			},
			want: "table todos row count mismatch",
		},
		{
			name: "tail-seq-off-by-one",
			mutate: func(m *drManifest) {
				m.Manager.Watermark.TailSeq++
			},
			want: "tail_seq mismatch",
		},
	} {
		t.Run("tamper-"+tamper.name, func(t *testing.T) {
			tamperedArchive := rewriteArchiveManifest(t, archiveKeyFile, keySpec{keyFile: drKeyPath}, tamper.mutate)
			stdout.Reset()
			stderr.Reset()
			err := Run(ctx, []string{
				"verify",
				"--home", home,
				"--archive", tamperedArchive,
				"--key-file", drKeyPath,
				"--record-drill",
				"--operator", "tamper-check",
			}, &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tamper.want) {
				t.Fatalf("verify tampered (%s) err = %v, want substring %q", tamper.name, err, tamper.want)
			}
			// Temp DBs MUST be dropped even when verification fails!
			assertNoVerifyTempDBs(t, ctx, hubTarget)
		})
	}

	// Confirm failed verify drill was recorded in dr_events.
	failedEv, ok, err := hubDB.LatestDREvent(ctx, db.DREventKindVerify, db.DREventOutcomeFailed)
	if err != nil || !ok || failedEv.Operator != "tamper-check" {
		t.Fatalf("expected failed verify drill event, got (%+v, ok=%v, err=%v)", failedEv, ok, err)
	}
}

func assertNoVerifyTempDBs(t *testing.T, ctx context.Context, target backup.Target) {
	t.Helper()
	conn, err := backup.AdminConnect(ctx, target)
	if err != nil {
		t.Fatalf("connect admin for temp DB check: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'persona_dr_verify_%'`)
	if err != nil {
		t.Fatal(err)
	}
	leaked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(leaked) > 0 {
		t.Fatalf("leaked temporary verification database(s): %v", leaked)
	}
}

func rewriteArchiveManifest(t *testing.T, srcArchive string, spec keySpec, mutate func(*drManifest)) string {
	t.Helper()
	work := t.TempDir()
	in, err := os.Open(srcArchive)
	if err != nil {
		t.Fatal(err)
	}
	var tarBuf bytes.Buffer
	if _, err := decryptStream(&tarBuf, in, spec); err != nil {
		in.Close()
		t.Fatal(err)
	}
	in.Close()

	// Extract files, mutate manifest, re-pack and re-encrypt.
	tr := tar.NewReader(&tarBuf)
	var manifest drManifest
	var members []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == drManifestName {
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			continue
		}
		dst := filepath.Join(work, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
		members = append(members, hdr.Name)
	}
	mutate(&manifest)
	// Keep file SHA-256 list intact (only manifest watermark changed).
	mBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, drManifestName), append(mBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	outArchive := filepath.Join(t.TempDir(), "tampered.psdr")
	all := append([]string{drManifestName}, members...)
	if _, _, err := publishEncryptedArchive(context.Background(), work, all, outArchive, spec, defaultChunkSize); err != nil {
		t.Fatal(err)
	}
	return outArchive
}

func replaceDBName(t *testing.T, rawURL, dbName string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + dbName
	return u.String()
}

// ---- Pure non-PG unit tests (B P0-1, B P1-1..P1-4, B P2-1..P2-6) ----

func TestResolveTargetsIsolation(t *testing.T) {
	home := t.TempDir()
	bundle := t.TempDir()
	for _, p := range []string{
		filepath.Join(home, "managers", "assistant"),
		filepath.Join(bundle, "runtime", "managers", "assistant"),
	} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"database_url":"postgres://127.0.0.1:5432/prod_hub"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "managers", "assistant", "manager.json"), []byte(`{"database_url":"postgres://127.0.0.1:5432/prod_mgr"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "runtime", "managers", "assistant", "manager.json"), []byte(`{"database_url":"postgres://127.0.0.1:5432/bundle_mgr"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Explicit --database-url WITHOUT --manager-database-url MUST stay Hub-only and never read Home/BundleHome manager.json.
	hub, mgr, hasMgr, err := resolveTargets(targetOpts{
		home:        home,
		bundleHome:  bundle,
		databaseURL: "postgres://127.0.0.1:5432/isolated_hub",
	})
	if err != nil || hasMgr || hub.Database != "isolated_hub" || mgr.Database != "" {
		t.Fatalf("hub-only explicit resolveTargets = (%+v, %+v, %v, %v)", hub, mgr, hasMgr, err)
	}

	// Explicit dual URLs (distinct) resolve both and give loopback Manager the same defaultContainer as Hub.
	hub, mgr, hasMgr, err = resolveTargets(targetOpts{
		home:               home,
		databaseURL:        "postgres://127.0.0.1:5432/isolated_hub",
		managerDatabaseURL: "postgres://127.0.0.1:5432/isolated_mgr",
	})
	if err != nil || !hasMgr || hub.Database != "isolated_hub" || mgr.Database != "isolated_mgr" || mgr.DefaultContainer != "persona-postgres" {
		t.Fatalf("dual explicit resolveTargets = (%+v, %+v, %v, %v)", hub, mgr, hasMgr, err)
	}

	// Explicit dual URLs targeting the SAME database must be rejected.
	if _, _, _, err := resolveTargets(targetOpts{
		databaseURL:        "postgres://127.0.0.1:5432/same_db",
		managerDatabaseURL: "postgres://127.0.0.1:5432/same_db",
	}); err == nil {
		t.Fatal("expected rejection when hub and manager URLs target the same database")
	}

	// Discovery via --home without explicit URLs resolves both.
	hub, mgr, hasMgr, err = resolveTargets(targetOpts{home: home})
	if err != nil || !hasMgr || hub.Database != "prod_hub" || mgr.Database != "prod_mgr" {
		t.Fatalf("home discovery resolveTargets = (%+v, %+v, %v, %v)", hub, mgr, hasMgr, err)
	}
}

func validTestManifest(withMgr bool) drManifest {
	sha := hex.EncodeToString(make([]byte, sha256.Size))
	m := drManifest{
		Format: drManifestFormat,
		Hub: drDatabaseEntry{
			Part: "hub", Database: "persona", DumpPath: drHubDumpName,
			Watermark: db.DRWatermark{
				Part: "hub", Database: "persona", SchemaCount: 10,
				TableRows: map[string]int64{"hub_settings": 1, "hub_dr_quarantine": 0},
			},
		},
		Files: []drFileEntry{{Path: drHubDumpName, Size: 12, SHA256: sha, Mode: 0o600}},
	}
	if withMgr {
		m.Manager = &drDatabaseEntry{
			Part: "manager", Database: "persona_manager", DumpPath: drMgrDumpName,
			Watermark: db.DRWatermark{
				Part: "manager", Database: "persona_manager", SchemaCount: 10,
				TableRows: map[string]int64{"manager_writer_leases": 1, "manager_dr_quarantine": 0},
			},
		}
		m.Files = append(m.Files, drFileEntry{Path: drMgrDumpName, Size: 12, SHA256: sha, Mode: 0o600})
	}
	return m
}

func TestDRManifestValidate(t *testing.T) {
	hubOnly := validTestManifest(false)
	if err := hubOnly.validate(); err != nil {
		t.Fatalf("valid hub-only manifest failed: %v", err)
	}
	dual := validTestManifest(true)
	if err := dual.validate(); err != nil {
		t.Fatalf("valid dual manifest failed: %v", err)
	}

	sha := hex.EncodeToString(make([]byte, sha256.Size))
	cases := []struct {
		name string
		make func() drManifest
	}{
		{"wrong-hub-part", func() drManifest { m := validTestManifest(false); m.Hub.Part = "manager"; return m }},
		{"wrong-hub-wm-part", func() drManifest { m := validTestManifest(false); m.Hub.Watermark.Part = "manager"; return m }},
		{"wrong-mgr-part", func() drManifest { m := validTestManifest(true); m.Manager.Part = "hub"; return m }},
		{"wrong-mgr-wm-part", func() drManifest { m := validTestManifest(true); m.Manager.Watermark.Part = "hub"; return m }},
		{"stray-mgr-dump", func() drManifest {
			m := validTestManifest(false)
			m.Files = append(m.Files, drFileEntry{Path: drMgrDumpName, Size: 1, SHA256: sha, Mode: 0o600})
			return m
		}},
		{"empty-schema-count", func() drManifest { m := validTestManifest(false); m.Hub.Watermark.SchemaCount = 0; return m }},
		{"missing-hub-role-table", func() drManifest {
			m := validTestManifest(false)
			delete(m.Hub.Watermark.TableRows, "hub_dr_quarantine")
			return m
		}},
		{"missing-mgr-role-table", func() drManifest {
			m := validTestManifest(true)
			delete(m.Manager.Watermark.TableRows, "manager_writer_leases")
			return m
		}},
		{"hub-key-fp-without-file", func() drManifest { m := validTestManifest(false); m.HubKeyFingerprint = "abcd"; return m }},
		{"hub-key-file-without-fp", func() drManifest {
			m := validTestManifest(false)
			m.Files = append(m.Files, drFileEntry{Path: drHubKeyName, Size: 32, SHA256: sha, Mode: 0o600})
			return m
		}},
		{"mgr-sealing-key-mismatch", func() drManifest {
			m := validTestManifest(true)
			m.Manager.Watermark.SealingKey = "fp-db"
			m.ManagerKeyFingerprint = "fp-other"
			m.Files = append(m.Files, drFileEntry{Path: drMgrKeyName, Size: 32, SHA256: sha, Mode: 0o600})
			return m
		}},
		{"mgr-sealing-key-missing-file", func() drManifest {
			m := validTestManifest(true)
			m.Manager.Watermark.SealingKey = "fp-db"
			return m
		}},
		{"zip-slip-member", func() drManifest {
			m := validTestManifest(false)
			m.Files = append(m.Files, drFileEntry{Path: "../evil", Size: 1, SHA256: sha, Mode: 0o600})
			return m
		}},
		{"bad-mode", func() drManifest { m := validTestManifest(false); m.Files[0].Mode = 0o644; return m }},
		{"duplicate-member", func() drManifest { m := validTestManifest(false); m.Files = append(m.Files, m.Files[0]); return m }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.make()
			if err := m.validate(); err == nil {
				t.Fatalf("expected validate() error for %s", tc.name)
			}
		})
	}
}

func TestExtractAndVerifyTarAdversarial(t *testing.T) {
	writeTar := func(t *testing.T, fn func(*tar.Writer)) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "test.tar")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(f)
		fn(tw)
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}
	hubBytes := []byte("dump-payload")
	hSum := sha256.Sum256(hubBytes)
	validM := validTestManifest(false)
	validM.Files[0] = drFileEntry{Path: drHubDumpName, Size: int64(len(hubBytes)), SHA256: hex.EncodeToString(hSum[:]), Mode: 0o600}
	validMBytes, err := json.Marshal(validM)
	if err != nil {
		t.Fatal(err)
	}

	// Clean tar succeeds.
	cleanTar := writeTar(t, func(tw *tar.Writer) {
		_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(validMBytes)
		_ = tw.WriteHeader(&tar.Header{Name: drHubDumpName, Mode: 0o600, Size: int64(len(hubBytes)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(hubBytes)
	})
	if _, err := extractAndVerifyTar(cleanTar, filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatalf("clean extractAndVerifyTar failed: %v", err)
	}

	cases := []struct {
		name  string
		build func(*tar.Writer)
	}{
		{"zip-slip", func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(validMBytes)
			_ = tw.WriteHeader(&tar.Header{Name: "../escape", Mode: 0o600, Size: 1, Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte("x"))
		}},
		{"symlink-member", func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(validMBytes)
			_ = tw.WriteHeader(&tar.Header{Name: drHubDumpName, Mode: 0o600, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		}},
		{"sparse-pax", func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{
				Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg,
				Format: tar.FormatPAX, PAXRecords: map[string]string{"GNU.sparse.major": "1"},
			})
			_, _ = tw.Write(validMBytes)
		}},
		{"duplicate-manifest", func(tw *tar.Writer) {
			for range 2 {
				_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg})
				_, _ = tw.Write(validMBytes)
			}
		}},
		{"missing-member", func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(validMBytes)
		}},
		{"sha256-mismatch", func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(validMBytes)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(validMBytes)
			_ = tw.WriteHeader(&tar.Header{Name: drHubDumpName, Mode: 0o600, Size: int64(len(hubBytes)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte("DUMP-PAYLOAD"))
		}},
		{"trailing-json-manifest", func(tw *tar.Writer) {
			bad := append(append([]byte(nil), validMBytes...), []byte(" {}")...)
			_ = tw.WriteHeader(&tar.Header{Name: drManifestName, Mode: 0o600, Size: int64(len(bad)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(bad)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTar(t, tc.build)
			if _, err := extractAndVerifyTar(p, filepath.Join(t.TempDir(), "out")); err == nil {
				t.Fatalf("expected extractAndVerifyTar error for %s", tc.name)
			}
		})
	}
}

func TestCompareWatermarksAndBundledKeys(t *testing.T) {
	base := db.DRWatermark{
		Part: "manager", TailSeq: 10, SchemaCount: 5, MeshTerm: 2, MaxBusEpoch: 3, MaxWriterEpoch: 4, LeaseEpoch: 6,
		SealingKey: "fp-1", TableRows: map[string]int64{"todos": 2},
	}
	if err := compareWatermarks(base, base); err != nil {
		t.Fatalf("identical watermarks failed: %v", err)
	}
	mutators := []func(*db.DRWatermark){
		func(w *db.DRWatermark) { w.TailSeq++ },
		func(w *db.DRWatermark) { w.SchemaCount++ },
		func(w *db.DRWatermark) { w.MeshTerm++ },
		func(w *db.DRWatermark) { w.MaxBusEpoch++ },
		func(w *db.DRWatermark) { w.MaxWriterEpoch++ },
		func(w *db.DRWatermark) { w.LeaseEpoch++ },
		func(w *db.DRWatermark) { w.SealingKey = "fp-2" },
		func(w *db.DRWatermark) { w.TableRows = map[string]int64{"todos": 3} },
		func(w *db.DRWatermark) { w.TableRows = map[string]int64{} },
	}
	for i, mut := range mutators {
		got := base
		got.TableRows = map[string]int64{"todos": 2}
		mut(&got)
		if err := compareWatermarks(base, got); err == nil {
			t.Fatalf("mutator %d was not caught by compareWatermarks", i)
		}
	}

	// Bundled key fingerprint check.
	extracted := t.TempDir()
	k, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(extracted, "runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(extracted, filepath.FromSlash(drHubKeyName)), k); err != nil {
		t.Fatal(err)
	}
	m := validTestManifest(false)
	m.HubKeyFingerprint = secretkey.Fingerprint(k)
	if err := verifyBundledKeyFingerprints(extracted, &m); err != nil {
		t.Fatalf("matching bundled key failed: %v", err)
	}
	m.HubKeyFingerprint = "00000000000000000000000000000000"
	if err := verifyBundledKeyFingerprints(extracted, &m); err == nil {
		t.Fatal("mismatched bundled key fingerprint accepted")
	}
}

func TestOpenArchive0600AndKeySpecVerify(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "ok.psdr")
	if err := os.WriteFile(good, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := openArchive0600(good)
	if err != nil {
		t.Fatalf("openArchive0600 valid: %v", err)
	}
	_ = f.Close()

	if runtime.GOOS != "windows" {
		loose := filepath.Join(dir, "loose.psdr")
		if err := os.WriteFile(loose, []byte("abc"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := openArchive0600(loose); err == nil {
			t.Fatal("mode 0644 archive accepted")
		}
		sym := filepath.Join(dir, "sym.psdr")
		if err := os.Symlink(good, sym); err != nil {
			t.Fatal(err)
		}
		if _, err := openArchive0600(sym); err == nil {
			t.Fatal("symlink archive accepted")
		}
		if _, err := openArchive0600(dir); err == nil {
			t.Fatal("directory archive accepted")
		}
	}

	shortKey := filepath.Join(dir, "short.key")
	if err := os.WriteFile(shortKey, []byte("too-short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (keySpec{keyFile: shortKey}).verifyReadable(); err == nil {
		t.Fatal("short key file accepted by verifyReadable")
	}
	if err := (keySpec{passphraseEnv: "PERSONA_DR_UNSET_ENV_FOR_TEST"}).verifyReadable(); err == nil {
		t.Fatal("unset passphrase env accepted by verifyReadable")
	}
}

func TestCollectRuntimeArtifactsAndScanWAL(t *testing.T) {
	// 1. Symlink tls/ directory must be rejected.
	homeSym := t.TempDir()
	realTLS := t.TempDir()
	if err := os.Symlink(realTLS, filepath.Join(homeSym, "tls")); err != nil {
		t.Fatal(err)
	}
	var mSym drManifest
	if err := collectRuntimeArtifacts(homeSym, t.TempDir(), &mSym); err == nil {
		t.Fatal("symlink tls/ directory accepted")
	}

	// 2. Multiple regular TLS files are all copied and .crt/.pem hashed from staged copies.
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tls", "a.crt"), []byte("cert-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tls", "b.key"), []byte("key-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tls", "c.pem"), []byte("pem-c"), 0o600); err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	var m drManifest
	if err := collectRuntimeArtifacts(home, staging, &m); err != nil {
		t.Fatalf("collectRuntimeArtifacts valid: %v", err)
	}
	if len(m.TLSCerts) != 2 || m.TLSCerts["a.crt"] == "" || m.TLSCerts["c.pem"] == "" {
		t.Fatalf("unexpected TLSCerts: %+v", m.TLSCerts)
	}
	if _, err := os.Stat(filepath.Join(staging, "runtime", "tls", "b.key")); err != nil {
		t.Fatalf("b.key missing from staging: %v", err)
	}

	// 3. scanWALArchive skips dotfiles/dirs and respects cancelled context.
	walDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(walDir, ".hidden"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(walDir, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(walDir, "000000010000000000000002"), []byte("seg2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(walDir, "000000010000000000000001"), []byte("seg1"), 0o600); err != nil {
		t.Fatal(err)
	}
	wal, err := scanWALArchive(t.Context(), walDir)
	if err != nil || len(wal.Files) != 2 || wal.Files[0].Name != "000000010000000000000001" {
		t.Fatalf("scanWALArchive = (%+v, %v)", wal, err)
	}
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := scanWALArchive(cancelCtx, walDir); err == nil {
		t.Fatal("scanWALArchive ignored cancelled context")
	}
}

func TestRestoreFileRejectsLibpqInjection(t *testing.T) {
	target := backup.Target{Part: "hub", URL: "postgres://127.0.0.1:5432/persona", Database: "persona"}
	for _, bad := range []string{"", "host=evil.example dbname=x", "postgres://evil.example/db"} {
		if err := backup.RestoreFile(t.Context(), target, bad, "/nonexistent"); err == nil || !strings.Contains(err.Error(), "connection string") {
			t.Fatalf("RestoreFile(%q) = %v, want connection string rejection", bad, err)
		}
	}
}
