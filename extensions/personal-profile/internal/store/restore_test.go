package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func requirePrivateBackup(test *testing.T, raw []byte, info BackupInfo, keys ...string) {
	test.Helper()
	secrets := [][]byte{[]byte(testPayload)}
	for _, keyHex := range keys {
		key, err := hex.DecodeString(keyHex)
		if err != nil {
			test.Fatal("invalid test key")
		}
		secrets = append(secrets, key, []byte(keyHex))
	}
	metadata := []byte(fmt.Sprintf("%+v", info))
	for _, secret := range secrets {
		if bytes.Contains(raw, secret) || bytes.Contains(metadata, secret) {
			test.Fatal("backup or metadata disclosed a secret")
		}
	}
}

func TestExportAndVerifyBackup(test *testing.T) {
	dir, keyHex := test.TempDir(), randomKey()
	store := openStore(test, dir, keyHex)
	save(test, store, 0, "first version")
	save(test, store, 1, testPayload)
	original := readVault(test, dir)
	want := BackupInfo{
		VaultID: store.VaultID(), FormatVersion: store.FormatVersion(), Version: 2,
		SizeBytes: int64(len(original)), SHA256: fmt.Sprintf("%x", sha256.Sum256(original)),
	}
	raw, info, err := store.ExportBackup()
	if err != nil || !bytes.Equal(raw, original) || info != want {
		test.Fatal("export did not describe the committed ciphertext")
	}
	verified, err := VerifyBackup(raw, keyHex)
	if err != nil || verified != want {
		test.Fatal("could not independently verify exported bytes")
	}
	backupDir := test.TempDir()
	path := filepath.Join(backupDir, "vault.pv")
	if err := os.WriteFile(path, []byte("previous backup"), 0o644); err != nil {
		test.Fatal(err)
	}
	previous, err := os.Stat(path)
	if err != nil {
		test.Fatal(err)
	}
	info, err = store.ExportBackupFile(path)
	if err != nil || info != want || !bytes.Equal(readVault(test, backupDir), original) {
		test.Fatal("backup file did not match the vault")
	}
	current, err := os.Stat(path)
	if err != nil || os.SameFile(previous, current) {
		test.Fatal("backup destination was not atomically replaced")
	}
	requireMode(test, path, 0o600)
	requirePrivateBackup(test, raw, info, keyHex)
	if err := os.Chmod(path, 0o400); err != nil {
		test.Fatal(err)
	}
	verified, err = VerifyBackupFile(path, keyHex)
	if err != nil || verified != want || !bytes.Equal(readVault(test, backupDir), original) || !bytes.Equal(readVault(test, dir), original) {
		test.Fatal("verification failed or modified a file")
	}
	requireMode(test, path, 0o400)
}

func TestExportRejectsInvalidLiveVault(test *testing.T) {
	dir, keyHex := test.TempDir(), randomKey()
	store := openStore(test, dir, keyHex)
	_, _, err := store.ExportBackup()
	requireError(test, err, os.ErrNotExist, keyHex)
	save(test, store, 0, testPayload)
	backupDir := test.TempDir()
	backup := filepath.Join(backupDir, "vault.pv")
	if _, err := store.ExportBackupFile(backup); err != nil {
		test.Fatal(err)
	}
	original := readVault(test, backupDir)
	otherDir := test.TempDir()
	save(test, openStore(test, otherDir, keyHex), 0, "unrelated vault")
	unknown := bytes.Clone(original)
	binary.BigEndian.PutUint32(unknown[4:], formatVersion+1)
	for _, scenario := range []struct {
		raw  []byte
		want error
	}{
		{readVault(test, otherDir), ErrCorruptedVault},
		{original[:len(original)-1], ErrCorruptedVault},
		{unknown, ErrUnsupportedFormat},
	} {
		if err := os.WriteFile(store.path, scenario.raw, 0o600); err != nil {
			test.Fatal(err)
		}
		raw, info, err := store.ExportBackup()
		requireError(test, err, scenario.want, keyHex)
		if raw != nil || info != (BackupInfo{}) {
			test.Fatal("export returned unverified data")
		}
		info, err = store.ExportBackupFile(backup)
		requireError(test, err, scenario.want, keyHex)
		if info != (BackupInfo{}) || !bytes.Equal(original, readVault(test, backupDir)) {
			test.Fatal("failed export replaced a good backup")
		}
	}
}

func requireRestored(test *testing.T, store *Store, info BackupInfo, want string) {
	test.Helper()
	payload, version, exists, err := store.Load()
	if err != nil || !exists || version != info.Version || string(payload) != want ||
		store.VaultID() != info.VaultID || store.FormatVersion() != info.FormatVersion {
		test.Fatal("restored vault did not preserve identity, version and payload")
	}
}

func TestRestoreToNewDirFromPortableFile(test *testing.T) {
	keyHex := randomKey()
	backup := filepath.Join(test.TempDir(), "portable.pv")
	const payload = "\x00" + testPayload + "\xff\n"
	var exported BackupInfo
	test.Run("original installation", func(test *testing.T) {
		store := openStore(test, test.TempDir(), keyHex)
		save(test, store, 0, "first version")
		save(test, store, 1, payload)
		var err error
		exported, err = store.ExportBackupFile(backup)
		if err != nil {
			test.Fatal(err)
		}
	})
	dir := filepath.Join(test.TempDir(), "new-manager", "data")
	info, err := RestoreToNewDir(dir, backup, keyHex)
	if err != nil || info != exported || info.Version != 2 {
		test.Fatal("cold restore did not reproduce the exported snapshot")
	}
	requireMode(test, dir, 0o700)
	requireMode(test, filepath.Join(dir, "vault.pv"), 0o600)
	raw, err := os.ReadFile(backup)
	if err != nil || !bytes.Equal(raw, readVault(test, dir)) {
		test.Fatal("cold restore changed the encrypted file")
	}
	requirePrivateBackup(test, raw, info, keyHex)
	restarted := openStore(test, dir, keyHex)
	requireRestored(test, restarted, exported, payload)
	save(test, restarted, 2, "newer version")
	newer := readVault(test, dir)
	_, err = RestoreToNewDir(dir, backup, keyHex)
	requireError(test, err, ErrVaultExists, keyHex)
	if !bytes.Equal(newer, readVault(test, dir)) {
		test.Fatal("cold restore overwrote a newer vault")
	}
}

func TestRestoreBackupAfterKeepData(test *testing.T) {
	dir, recoveryKey, newKey := test.TempDir(), randomKey(), randomKey()
	initial := openStore(test, dir, recoveryKey)
	save(test, initial, 0, "first version")
	save(test, initial, 1, testPayload)
	raw, exported, err := initial.ExportBackup()
	if err != nil {
		test.Fatal(err)
	}
	_, err = Open(dir, "")
	requireError(test, err, ErrMissingKey, recoveryKey)
	if !bytes.Equal(raw, readVault(test, dir)) {
		test.Fatal("missing Manager secret replaced retained data")
	}
	reinstalled := openStore(test, dir, recoveryKey)
	requireRestored(test, reinstalled, exported, testPayload)
	save(test, reinstalled, 2, "later version")
	info, err := RestoreBackup(dir, raw, recoveryKey, strings.ToUpper(recoveryKey))
	if err != nil || info != exported || !bytes.Equal(raw, readVault(test, dir)) {
		test.Fatal("same-key restore did not roll back to the backup")
	}
	requireRestored(test, reinstalled, exported, testPayload)
	_, err = Open(dir, newKey)
	requireError(test, err, ErrInvalidKey, recoveryKey, newKey)
	info, err = RestoreBackup(dir, raw, recoveryKey, newKey)
	if err != nil || info.SHA256 == exported.SHA256 {
		test.Fatal("restore under a new Manager key did not re-encrypt")
	}
	rotated := readVault(test, dir)
	verified, err := VerifyBackup(rotated, newKey)
	if err != nil || verified != info {
		test.Fatal("restore metadata does not describe the new ciphertext")
	}
	_, err = Open(dir, recoveryKey)
	requireError(test, err, ErrInvalidKey, recoveryKey, newKey)
	restarted := openStore(test, dir, newKey)
	requireRestored(test, restarted, exported, testPayload)
	original, err := decodeEnvelope(initial.key, raw)
	if err != nil {
		test.Fatal("restore modified the source backup")
	}
	restored, err := decodeEnvelope(restarted.key, rotated)
	if err != nil || original.dek == restored.dek {
		test.Fatal("restore reused the old data key")
	}
	requirePrivateBackup(test, raw, exported, recoveryKey, hex.EncodeToString(original.dek[:]))
	requirePrivateBackup(test, rotated, info, recoveryKey, newKey, hex.EncodeToString(restored.dek[:]))
	save(test, restarted, 2, "updated after restore")
}

func TestInvalidBackupNeverChangesVault(test *testing.T) {
	dir, keyHex := test.TempDir(), randomKey()
	store := openStore(test, dir, keyHex)
	save(test, store, 0, testPayload)
	raw := readVault(test, dir)
	save(test, store, 1, "live version")
	live, info, err := store.ExportBackup()
	if err != nil {
		test.Fatal(err)
	}
	before, err := os.Stat(store.path)
	if err != nil {
		test.Fatal(err)
	}
	corrupt := bytes.Clone(raw)
	corrupt[len(corrupt)-1] ^= 1
	unknown := bytes.Clone(raw)
	binary.BigEndian.PutUint32(unknown[4:], formatVersion+1)
	zeroVersion := bytes.Clone(raw)
	binary.BigEndian.PutUint64(zeroVersion[25:], 0)
	_, err = VerifyBackup([]byte(testPayload), keyHex)
	requireError(test, err, ErrCorruptedVault, keyHex)
	for _, scenario := range []struct {
		name   string
		raw    []byte
		keyHex string
		want   error
	}{
		{"missing key", raw, "", ErrMissingKey},
		{"malformed key", raw, keyHex[:63] + "!", ErrInvalidKey},
		{"wrong key", raw, randomKey(), ErrInvalidKey},
		{"tampered payload", corrupt, keyHex, ErrCorruptedVault},
		{"truncated header", raw[:7], keyHex, ErrCorruptedVault},
		{"truncated tag", raw[:len(raw)-1], keyHex, ErrCorruptedVault},
		{"unknown format", unknown, keyHex, ErrUnsupportedFormat},
		{"zero version", zeroVersion, keyHex, ErrCorruptedVault},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			checkFailure := func(got BackupInfo, err error) {
				test.Helper()
				requireError(test, err, scenario.want, keyHex, scenario.keyHex, "live version")
				if got != (BackupInfo{}) {
					test.Fatal("failure returned unauthenticated metadata")
				}
			}
			checkFailure(VerifyBackup(scenario.raw, scenario.keyHex))
			checkFailure(RestoreBackup(dir, scenario.raw, scenario.keyHex, keyHex))
			path := filepath.Join(test.TempDir(), "portable.pv")
			if err := os.WriteFile(path, scenario.raw, 0o600); err != nil {
				test.Fatal(err)
			}
			newDir := filepath.Join(test.TempDir(), "new-manager")
			checkFailure(VerifyBackupFile(path, scenario.keyHex))
			checkFailure(RestoreToNewDir(newDir, path, scenario.keyHex))
			if _, err := os.Stat(newDir); !os.IsNotExist(err) {
				test.Fatal("invalid backup created a data directory")
			}
			after, err := os.Stat(store.path)
			if err != nil || !os.SameFile(before, after) || !bytes.Equal(live, readVault(test, dir)) {
				test.Fatal("failed verification or restore replaced the live vault")
			}
			requireRestored(test, store, info, "live version")
		})
	}
	for _, target := range []string{"", keyHex[:63]} {
		_, err := RestoreBackup(dir, raw, keyHex, target)
		want := ErrInvalidKey
		if target == "" {
			want = ErrMissingKey
		}
		requireError(test, err, want, keyHex, target)
		if !bytes.Equal(live, readVault(test, dir)) {
			test.Fatal("invalid target key changed the live vault")
		}
	}
}

func TestConcurrentColdRestoreDoesNotOverwrite(test *testing.T) {
	dir, keyHex := test.TempDir(), randomKey()
	store := openStore(test, test.TempDir(), keyHex)
	save(test, store, 0, testPayload)
	if err := os.Chmod(dir, 0o755); err != nil {
		test.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			_, err := RestoreToNewDir(dir, store.path, keyHex)
			results <- err
		}()
	}
	close(start)
	winners := 0
	for range cap(results) {
		if err := <-results; err == nil {
			winners++
		} else {
			requireError(test, err, ErrVaultExists, keyHex)
		}
	}
	if winners != 1 {
		test.Fatalf("got %d successful cold restores, want one", winners)
	}
	requireMode(test, dir, 0o700)
	requireMode(test, filepath.Join(dir, "vault.pv"), 0o600)
}
