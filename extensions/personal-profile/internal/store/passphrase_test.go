package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const otherPassphrase = "another passphrase"

func passphraseStore(t *testing.T, dir string) *Store {
	t.Helper()
	store := openStore(t, dir, randomKey())
	save(t, store, 0, testPayload)
	if version, err := store.EnablePassphrase(testPassphrase); err != nil || version != 2 {
		t.Fatalf("enable passphrase: version %d, error %v", version, err)
	}
	return store
}

func TestProbeAndOpenModes(t *testing.T) {
	fastKDF(t)
	dir := filepath.Join(t.TempDir(), "data")
	if info, err := Probe(dir); err != nil || info != (ProbeInfo{}) {
		t.Fatal("uninitialized vault not recognized")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("probe created a directory")
	}
	_, err := OpenWithPassphrase(dir, testPassphrase)
	requireError(t, err, os.ErrNotExist)
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	save(t, store, 0, testPayload)
	want := ProbeInfo{Exists: true, KeyMode: KeyModeVaultKey, VaultID: store.VaultID(), Version: 1, FormatVersion: 1}
	if info, err := Probe(dir); err != nil || info != want {
		t.Fatal("vault key header not recognized")
	}
	_, err = OpenLocked(dir)
	requireError(t, err, ErrKeyMode)
	if _, err := store.EnablePassphrase(testPassphrase); err != nil {
		t.Fatal(err)
	}
	want.KeyMode, want.Version = KeyModePassphrase, 2
	if info, err := Probe(dir); err != nil || info != want {
		t.Fatal("passphrase header not recognized")
	}
	raw := readVault(t, dir)
	for _, secret := range []string{keyHex, "", "invalid", randomKey()} {
		opened, err := Open(dir, secret)
		requireError(t, err, ErrPassphraseRequired, secret)
		if opened != nil || !bytes.Equal(raw, readVault(t, dir)) {
			t.Fatal("Manager key opened or replaced a passphrase vault")
		}
	}
	for _, span := range [][2]int{{0, 4}, {4, 8}, {8, 9}, {9, 25}, {25, 33}, {33, 34}, {50, 54}, {54, 58}, {58, 59}, {59, 59}} {
		damaged := bytes.Clone(raw)
		if span[0] == span[1] {
			damaged = damaged[:span[0]]
		} else {
			clear(damaged[span[0]:span[1]])
		}
		if err := os.WriteFile(store.path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if info, err := Probe(dir); err == nil || info != (ProbeInfo{}) {
			t.Fatalf("accepted damaged header at %d", span[0])
		}
	}
}

func TestLockUnlockAndRestart(t *testing.T) {
	fastKDF(t)
	dir := t.TempDir()
	store := passphraseStore(t, dir)
	save(t, store, 2, "saved after enabling")
	raw := readVault(t, dir)
	material := store.key.material
	store.Lock()
	store.Lock()
	if !bytes.Equal(material, make([]byte, keySize)) || !store.IsLocked() {
		t.Fatal("Lock retained key bytes")
	}
	locked, err := OpenLocked(dir)
	if err != nil || !locked.IsLocked() || locked.KeyMode() != KeyModePassphrase || locked.VaultID() != store.VaultID() {
		t.Fatal("could not reopen locked vault")
	}
	for _, handle := range []*Store{store, locked} {
		requireError(t, handle.Unlock(otherPassphrase), ErrInvalidKey, otherPassphrase)
		payload, version, exists, err := handle.Load()
		requireError(t, err, ErrLocked)
		if payload != nil || exists || version != 0 || !handle.IsLocked() {
			t.Fatal("failed unlock released data")
		}
		_, err = handle.Save(3, nil)
		requireError(t, err, ErrLocked)
		_, _, err = handle.ExportBackup()
		requireError(t, err, ErrLocked)
		_, err = handle.ExportBackupFile(filepath.Join(dir, "copy"))
		requireError(t, err, ErrLocked)
		_, err = handle.EnablePassphrase(testPassphrase)
		requireError(t, err, ErrLocked)
		_, err = handle.ChangePassphrase(testPassphrase, otherPassphrase)
		requireError(t, err, ErrLocked)
		_, err = handle.DisablePassphrase(testPassphrase, randomKey())
		requireError(t, err, ErrLocked)
		if !bytes.Equal(raw, readVault(t, dir)) {
			t.Fatal("locked operation wrote to disk")
		}
		if err := handle.Unlock(testPassphrase); err != nil || handle.IsLocked() {
			t.Fatal("correct passphrase did not unlock")
		}
	}
	if opened, err := OpenWithPassphrase(dir, otherPassphrase); err == nil || opened != nil {
		t.Fatal("wrong passphrase opened vault")
	}
	restarted, err := OpenWithPassphrase(dir, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	requireRestored(t, restarted, BackupInfo{VaultID: store.VaultID(), FormatVersion: 1, Version: 3}, "saved after enabling")
}

func TestUnlockAuthenticatesTheProbedVault(t *testing.T) {
	fastKDF(t)
	dir := t.TempDir()
	store := passphraseStore(t, dir)
	damaged := readVault(t, dir)
	damaged[len(damaged)-1] ^= 1
	if err := os.WriteFile(store.path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	locked, err := OpenLocked(dir)
	if err != nil {
		t.Fatal("header probe tried to authenticate the payload")
	}
	requireError(t, locked.Unlock(testPassphrase), ErrCorruptedVault)
	_, err = store.ChangePassphrase(testPassphrase, otherPassphrase)
	requireError(t, err, ErrCorruptedVault)
	if !locked.IsLocked() || !bytes.Equal(damaged, readVault(t, dir)) {
		t.Fatal("accepted or replaced a damaged snapshot")
	}
	other := t.TempDir()
	passphraseStore(t, other)
	if err := os.WriteFile(store.path, readVault(t, other), 0o600); err != nil {
		t.Fatal(err)
	}
	requireError(t, locked.Unlock(testPassphrase), ErrCorruptedVault)
	if !locked.IsLocked() {
		t.Fatal("unlock silently switched vault identities")
	}
}

func requireRotated(t *testing.T, before *snapshot, oldKey []byte, after *snapshot, raw []byte) {
	t.Helper()
	if before.dek == after.dek || before.id != after.id || !bytes.Equal(before.payload, after.payload) {
		t.Fatal("rotation failed to replace the DEK or preserve the vault")
	}
	header, err := readHeader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	oldWrapper, err := newGCM(oldKey)
	if err != nil {
		t.Fatal(err)
	}
	size := header.size()
	start := size + keySize + oldWrapper.Overhead()
	if _, err := oldWrapper.Open(nil, nil, raw[size:start], raw[:size]); err == nil {
		t.Fatal("old KEK still unwraps the new DEK")
	}
	for _, mask := range []byte{0, 1} {
		oldDEK := before.dek
		oldDEK[0] ^= mask
		oldCipher, err := newGCM(oldDEK[:])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := oldCipher.Open(nil, nil, raw[start:], raw[:size]); err == nil {
			t.Fatal("old or modified DEK decrypted new data")
		}
	}
}

func TestRotateEveryTransition(t *testing.T) {
	fastKDF(t)
	dir, keyHex := t.TempDir(), randomKey()
	store := openStore(t, dir, keyHex)
	save(t, store, 0, testPayload)
	stale := openStore(t, dir, keyHex)
	rotate := func(mode KeyMode, change func() (uint64, error)) {
		t.Helper()
		before, err := decodeEnvelope(store.key, readVault(t, dir))
		if err != nil {
			t.Fatal(err)
		}
		old := store.key
		oldKey := bytes.Clone(old.material)
		version, err := change()
		if err != nil || version != before.version+1 || store.KeyMode() != mode || store.IsLocked() {
			t.Fatalf("rotation: version %d, error %v", version, err)
		}
		if !bytes.Equal(old.material, make([]byte, keySize)) || old.kdf.Salt == store.key.kdf.Salt {
			t.Fatal("retained KEK or reused salt")
		}
		raw := readVault(t, dir)
		after, err := decodeEnvelope(store.key, raw)
		if err != nil || after.version != version || string(after.payload) != testPayload {
			t.Fatal("rotation lost data or did not commit its version")
		}
		requireRotated(t, before, oldKey, after, raw)
		_, err = store.Save(before.version, nil)
		requireError(t, err, ErrVersionConflict)
	}
	_, err := store.EnablePassphrase("short")
	requireError(t, err, ErrInvalidPassphrase)
	rotate(KeyModePassphrase, func() (uint64, error) { return store.EnablePassphrase(testPassphrase) })
	original := readVault(t, dir)
	_, err = stale.Save(2, nil)
	requireError(t, err, ErrPassphraseRequired)
	_, err = store.EnablePassphrase(otherPassphrase)
	requireError(t, err, ErrKeyMode)
	_, err = store.ChangePassphrase(otherPassphrase, testPassphrase)
	requireError(t, err, ErrInvalidKey, otherPassphrase)
	_, err = store.ChangePassphrase(testPassphrase, "")
	requireError(t, err, ErrInvalidPassphrase)
	_, err = store.DisablePassphrase(otherPassphrase, keyHex)
	requireError(t, err, ErrInvalidKey, otherPassphrase, keyHex)
	_, err = store.DisablePassphrase(testPassphrase, "bad key")
	requireError(t, err, ErrInvalidKey)
	if !bytes.Equal(original, readVault(t, dir)) {
		t.Fatal("failed rotation replaced the vault")
	}
	rotate(KeyModePassphrase, func() (uint64, error) { return store.ChangePassphrase(testPassphrase, otherPassphrase) })
	_, err = OpenWithPassphrase(dir, testPassphrase)
	requireError(t, err, ErrInvalidKey, testPassphrase)
	store, err = OpenWithPassphrase(dir, otherPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	rotate(KeyModeVaultKey, func() (uint64, error) { return store.DisablePassphrase(otherPassphrase, keyHex) })
	requireRestored(t, openStore(t, dir, keyHex), BackupInfo{VaultID: store.VaultID(), Version: 4, FormatVersion: 1}, testPayload)
}

func TestRotationCommitsBeforeDirectorySync(test *testing.T) {
	fastKDF(test)
	dir, key := test.TempDir(), randomKey()
	save(test, openStore(test, dir, key), 0, testPayload)
	fault := errors.New("directory sync failed")
	file, err := OpenWithDirSync(dir, key, func(*os.File) error { return fault })
	if err != nil {
		test.Fatal(err)
	}
	oldKey := file.key.material
	version, err := file.EnablePassphrase(testPassphrase)
	if version != 2 || !errors.Is(err, ErrDirSync) || !errors.Is(err, errReplaced) || !errors.Is(err, fault) {
		test.Fatalf("rotation returned %d, %v", version, err)
	}
	if !bytes.Equal(oldKey, make([]byte, keySize)) {
		test.Fatal("rotation retained the previous KEK")
	}
	reopened, err := OpenWithPassphrase(dir, testPassphrase)
	if err != nil {
		test.Fatal(err)
	}
	for _, handle := range []*Store{file, reopened} {
		payload, current, _, err := handle.Load()
		if err != nil || current != version || string(payload) != testPayload {
			test.Fatalf("rotation lost data or diverged from disk: version %d, error %v", current, err)
		}
	}
}

func TestConcurrentLockAndRotation(t *testing.T) {
	fastKDF(t)
	dir := t.TempDir()
	store := passphraseStore(t, dir)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			store.Lock()
			if err := store.Unlock(testPassphrase); err != nil {
				t.Error(err)
			}
		})
		workers.Go(func() {
			store.IsLocked()
			if store.KeyMode() != KeyModePassphrase {
				t.Error("unexpected mode")
			}
			if _, err := store.ChangePassphrase(testPassphrase, testPassphrase); err != nil && !errors.Is(err, ErrLocked) {
				t.Error(err)
			}
		})
		workers.Go(func() {
			if payload, _, _, err := store.Load(); !errors.Is(err, ErrLocked) && (err != nil || string(payload) != testPayload) {
				t.Error("read an incomplete snapshot")
			}
			if _, _, err := store.ExportBackup(); err != nil && !errors.Is(err, ErrLocked) {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	if _, err := OpenWithPassphrase(dir, testPassphrase); err != nil {
		t.Fatal(err)
	}
}
