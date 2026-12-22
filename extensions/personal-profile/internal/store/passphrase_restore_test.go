package store

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortablePassphraseBackup(t *testing.T) {
	fastKDF(t)
	source := passphraseStore(t, t.TempDir())
	path := filepath.Join(t.TempDir(), "portable.pv")
	exported, err := source.ExportBackupFile(path)
	if err != nil {
		t.Fatal(err)
	}
	keyHex := hex.EncodeToString(source.key.material)
	source.Lock()
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	requirePrivateBackup(t, raw, exported, keyHex)
	if bytes.Contains(raw, []byte(testPassphrase)) {
		t.Fatal("backup contains passphrase")
	}
	_, err = VerifyBackup(raw, keyHex)
	requireError(t, err, ErrPassphraseRequired, keyHex)
	for _, verify := range []func() (BackupInfo, error){
		func() (BackupInfo, error) { return VerifyBackupWithPassphrase(raw, testPassphrase) },
		func() (BackupInfo, error) { return VerifyBackupFileWithPassphrase(path, testPassphrase) },
	} {
		if info, err := verify(); err != nil || info != exported {
			t.Fatal("passphrase verification changed backup metadata")
		}
	}
	dir := filepath.Join(t.TempDir(), "fresh", "data")
	info, err := RestoreToNewDirWithPassphrase(dir, path, testPassphrase)
	if err != nil || info != exported || !bytes.Equal(raw, readVault(t, dir)) {
		t.Fatal("cold restore changed the backup")
	}
	requireMode(t, path, 0o400)
	requireMode(t, dir, 0o700)
	requireMode(t, filepath.Join(dir, "vault.pv"), 0o600)
	restarted, err := OpenWithPassphrase(dir, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	requireRestored(t, restarted, info, testPayload)
	save(t, restarted, info.Version, "newer")
	live := readVault(t, dir)
	_, err = RestoreToNewDirWithPassphrase(dir, path, testPassphrase)
	requireError(t, err, ErrVaultExists)
	if !bytes.Equal(live, readVault(t, dir)) {
		t.Fatal("cold restore overwrote a live vault")
	}
	info, err = RestoreBackupWithPassphrase(dir, raw, testPassphrase, testPassphrase)
	if err != nil || info != exported || !bytes.Equal(raw, readVault(t, dir)) {
		t.Fatal("explicit same-passphrase restore failed")
	}
}

func TestRestoreRotatesKeysAndPreservesBackupVersion(t *testing.T) {
	fastKDF(t)
	source := passphraseStore(t, t.TempDir())
	raw, info, err := source.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	before, err := decodeEnvelope(source.key, raw)
	if err != nil {
		t.Fatal(err)
	}
	dir, keyHex := t.TempDir(), randomKey()
	changed, err := RestoreBackupWithPassphrase(dir, raw, testPassphrase, otherPassphrase)
	if err != nil || changed.Version != info.Version || changed.SHA256 == info.SHA256 {
		t.Fatal("restore did not re-encrypt the backup")
	}
	_, err = OpenWithPassphrase(dir, testPassphrase)
	requireError(t, err, ErrInvalidKey, testPassphrase)
	newRaw := readVault(t, dir)
	after, key, err := decodePassphrase(newRaw, otherPassphrase)
	if err != nil || source.key.kdf.Salt == key.kdf.Salt || backupInfo(newRaw, after) != changed {
		t.Fatal("new passphrase or salt not installed")
	}
	requireRotated(t, before, source.key.material, after, newRaw)
	if _, err := RestoreBackupWithPassphrase(dir, newRaw, otherPassphrase, strings.ToUpper(otherPassphrase)); err != nil {
		t.Fatal(err)
	}
	_, err = OpenWithPassphrase(dir, otherPassphrase)
	requireError(t, err, ErrInvalidKey, otherPassphrase)
	managed, err := RestorePassphraseBackupToVaultKey(dir, raw, testPassphrase, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	store := openStore(t, dir, keyHex)
	requireRestored(t, store, info, testPayload)
	managedRaw := readVault(t, dir)
	managedState, err := decodeEnvelope(store.key, managedRaw)
	if err != nil || backupInfo(managedRaw, managedState) != managed {
		t.Fatal("vault key restore returned incorrect metadata")
	}
	requireRotated(t, before, source.key.material, managedState, managedRaw)
	if _, err := RestoreVaultKeyBackupToPassphrase(dir, managedRaw, keyHex, testPassphrase); err != nil {
		t.Fatal(err)
	}
	upgraded := readVault(t, dir)
	upgradedState, _, err := decodePassphrase(upgraded, testPassphrase)
	if err != nil || upgradedState.version != info.Version {
		t.Fatal("could not recover a legacy backup under a passphrase")
	}
	requireRotated(t, managedState, store.key.material, upgradedState, upgraded)
	if verified, err := VerifyBackupWithPassphrase(raw, testPassphrase); err != nil || verified != info {
		t.Fatal("changing the restore key modified the source backup")
	}
}

func TestPassphraseRestoreRejectsInvalidInputBeforeWriting(t *testing.T) {
	fastKDF(t)
	dir := t.TempDir()
	store := passphraseStore(t, dir)
	raw := readVault(t, dir)
	save(t, store, 2, "live")
	live := readVault(t, dir)
	bad := bytes.Clone(raw)
	bad[len(bad)-1] ^= 1
	check := func(info BackupInfo, err error) {
		t.Helper()
		if err == nil || info != (BackupInfo{}) || !bytes.Equal(live, readVault(t, dir)) {
			t.Fatal("failed verification or restore returned metadata or changed the vault")
		}
	}
	check(VerifyBackupWithPassphrase(bad, testPassphrase))
	check(VerifyBackupFileWithPassphrase(store.path, otherPassphrase))
	check(RestoreBackupWithPassphrase(dir, bad, testPassphrase, otherPassphrase))
	check(RestoreBackupWithPassphrase(dir, raw, otherPassphrase, testPassphrase))
	check(RestoreBackupWithPassphrase(dir, raw, testPassphrase, ""))
	check(RestorePassphraseBackupToVaultKey(dir, raw, testPassphrase, "invalid"))
	check(RestoreBackup(dir, raw, randomKey(), randomKey()))
	newDir := filepath.Join(t.TempDir(), "fresh")
	check(RestoreToNewDirWithPassphrase(newDir, store.path, otherPassphrase))
	if _, err := os.Stat(newDir); !os.IsNotExist(err) {
		t.Fatal("failed verification created a data directory")
	}
}
