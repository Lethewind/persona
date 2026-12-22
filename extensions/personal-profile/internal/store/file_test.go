package store

import (
	"bytes"
	"encoding/hex"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

func openStore(t *testing.T, dir, keyHex string) *Store {
	t.Helper()
	store, err := Open(dir, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func save(t *testing.T, store *Store, expected uint64, payload string) {
	t.Helper()
	version, err := store.Save(expected, []byte(payload))
	if err != nil || version != expected+1 {
		t.Fatalf("Save: version %d, error %v", version, err)
	}
}

func readVault(t *testing.T, dir string) []byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "vault.pv" {
		t.Fatal("expected only vault.pv in the data directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "vault.pv"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func requireMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != mode {
		t.Fatalf("expected %s to have mode %o", filepath.Base(path), mode)
	}
}

func TestStoreRestartAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	requireMode(t, dir, 0o700)
	if payload, version, exists, err := store.Load(); payload != nil || version != 0 || exists || err != nil {
		t.Fatal("new store was not empty")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("opening an empty store created a file")
	}
	if store.VaultID() == "" || store.FormatVersion() != 1 {
		t.Fatal("missing vault metadata")
	}
	save(t, store, 0, testPayload)
	path := filepath.Join(dir, "vault.pv")
	requireMode(t, path, 0o600)
	raw := readVault(t, dir)
	key, _ := hex.DecodeString(keyHex)
	for _, secret := range [][]byte{key, []byte(keyHex), []byte(testPayload)} {
		if bytes.Contains(raw, secret) {
			t.Fatal("secret on disk")
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	restarted := openStore(t, dir, keyHex)
	requireMode(t, dir, 0o700)
	requireMode(t, path, 0o600)
	if restarted.VaultID() != store.VaultID() || restarted.FormatVersion() != store.FormatVersion() {
		t.Fatal("metadata changed on restart")
	}
	if payload, version, exists, err := restarted.Load(); string(payload) != testPayload || version != 1 || !exists || err != nil {
		t.Fatal("could not recover the first snapshot")
	}
	save(t, restarted, 1, "")
	requireMode(t, path, 0o600)
	if payload, version, exists, err := store.Load(); len(payload) != 0 || version != 2 || !exists || err != nil {
		t.Fatal("empty payload confused with absent vault")
	}
	first, err := decodeEnvelope(store.key, raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := decodeEnvelope(store.key, readVault(t, dir))
	if err != nil || first.dek != second.dek || first.id != second.id || bytes.Equal(first.dek[:], key) {
		t.Fatal("expected a stable, independent vault data key")
	}
	otherDir := t.TempDir()
	other := openStore(t, otherDir, keyHex)
	save(t, other, 0, testPayload)
	independent, err := decodeEnvelope(store.key, readVault(t, otherDir))
	if err != nil || independent.dek == first.dek || other.VaultID() == store.VaultID() {
		t.Fatal("separate vaults reused a data key or ID")
	}
}

func TestOpenRejectsMissingInvalidAndWrongKeys(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	save(t, openStore(t, dir, keyHex), 0, testPayload)
	original := readVault(t, dir)
	for _, test := range []struct {
		key  string
		want error
	}{{"", ErrMissingKey}, {keyHex[:63] + "!", ErrInvalidKey}, {randomKey(), ErrInvalidKey}} {
		store, err := Open(dir, test.key)
		requireError(t, err, test.want, keyHex, test.key)
		if store != nil || !bytes.Equal(original, readVault(t, dir)) {
			t.Fatal("failed key check opened or replaced the vault")
		}
	}
}

func TestStoreRejectsDamagedSnapshots(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	save(t, store, 0, testPayload)
	original := readVault(t, dir)
	for _, test := range []struct {
		name   string
		offset int
		want   error
	}{
		{"magic", 0, ErrCorruptedVault},
		{"format", 7, ErrUnsupportedFormat},
		{"mode", 8, ErrCorruptedVault},
		{"id", 9, ErrCorruptedVault},
		{"version", 25, ErrCorruptedVault},
		{"wrapped key", 33, ErrCorruptedVault},
		{"ciphertext", len(original) - 1, ErrCorruptedVault},
		{"truncated", -1, ErrCorruptedVault},
		{"empty", -len(original), ErrCorruptedVault},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := bytes.Clone(original)
			if test.offset < 0 {
				raw = raw[:len(raw)+test.offset]
			} else {
				raw[test.offset] ^= 1
			}
			if err := os.WriteFile(filepath.Join(dir, "vault.pv"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			opened, err := Open(dir, keyHex)
			requireError(t, err, test.want, keyHex)
			payload, version, _, err := store.Load()
			requireError(t, err, test.want, keyHex)
			updated, err := store.Save(1, []byte(testPayload))
			requireError(t, err, test.want, keyHex)
			if opened != nil || payload != nil || version != 0 || updated != 0 || !bytes.Equal(raw, readVault(t, dir)) {
				t.Fatal("damaged snapshot disclosed data or was overwritten")
			}
		})
	}
}

func TestSaveRejectsVersionConflicts(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	_, err := store.Save(1, nil)
	requireError(t, err, ErrVersionConflict, keyHex)
	save(t, store, 0, testPayload)
	save(t, store, 1, testPayload)
	original := readVault(t, dir)
	for _, expected := range []uint64{0, 1, 3} {
		_, err := store.Save(expected, nil)
		requireError(t, err, ErrVersionConflict, keyHex)
		if expected == 0 {
			requireError(t, err, ErrVaultExists, keyHex)
		}
	}
	if !bytes.Equal(original, readVault(t, dir)) {
		t.Fatal("conflicting write changed the snapshot")
	}
	state, err := decodeEnvelope(store.key, original)
	if err != nil {
		t.Fatal(err)
	}
	state.version = math.MaxUint64
	last, err := state.encode(store.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vault.pv"), last, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = store.Save(math.MaxUint64, nil)
	requireError(t, err, ErrVersionConflict, keyHex)
	_, err = store.EnablePassphrase(testPassphrase)
	requireError(t, err, ErrVersionConflict, keyHex)
	if !bytes.Equal(last, readVault(t, dir)) {
		t.Fatal("version wrapped around")
	}
}

func TestStoreDoesNotFollowDanglingLinks(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	path := filepath.Join(dir, "vault.pv")
	if err := os.Symlink("missing", path); err != nil {
		t.Fatal(err)
	}
	_, err := Open(dir, keyHex)
	requireError(t, err, ErrCorruptedVault, keyHex)
	_, err = store.Save(0, []byte(testPayload))
	requireError(t, err, ErrCorruptedVault, keyHex)
	if target, err := os.Readlink(path); err != nil || target != "missing" {
		t.Fatal("treated an existing vault entry as an empty store")
	}
}

func TestStoreRejectsAnotherVaultAtSameVersion(t *testing.T) {
	dir, otherDir := t.TempDir(), t.TempDir()
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	save(t, store, 0, testPayload)
	save(t, openStore(t, otherDir, keyHex), 0, "other")
	other := readVault(t, otherDir)
	if err := os.WriteFile(filepath.Join(dir, "vault.pv"), other, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := store.Load()
	requireError(t, err, ErrCorruptedVault, keyHex)
	_, err = store.Save(1, []byte(testPayload))
	requireError(t, err, ErrVersionConflict, keyHex)
	if !bytes.Equal(other, readVault(t, dir)) {
		t.Fatal("stale handle overwrote a different vault")
	}
}

func TestConcurrentReadersAndWriters(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	first := openStore(t, dir, keyHex)
	save(t, first, 0, testPayload)
	second := openStore(t, dir, keyHex)
	start := make(chan struct{})
	var workers sync.WaitGroup
	const writers = 16
	results := make(chan error, writers)
	for index := range writers {
		store := []*Store{first, second}[index%2]
		workers.Go(func() {
			<-start
			_, err := store.Save(1, []byte("updated"))
			results <- err
		})
		workers.Go(func() {
			<-start
			payload, version, exists, err := store.Load()
			if err != nil || !exists || !((version == 1 && string(payload) == testPayload) || (version == 2 && string(payload) == "updated")) {
				t.Error("reader saw an incomplete snapshot")
			}
		})
	}
	close(start)
	workers.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			requireError(t, err, ErrVersionConflict, keyHex)
		}
	}
	if successes != 1 {
		t.Fatalf("got %d commits for one expected version", successes)
	}
	if payload, version, exists, err := first.Load(); string(payload) != "updated" || version != 2 || !exists || err != nil {
		t.Fatal("winning write did not persist")
	}
}

func TestPartialWritePreservesSnapshot(t *testing.T) {
	if os.Getenv("VAULT_FILE_LIMIT_TEST") != "1" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPartialWritePreservesSnapshot$")
		child.Env = append(os.Environ(), "VAULT_FILE_LIMIT_TEST=1")
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("file limit subprocess: %v\n%s", err, output)
		}
		return
	}
	fastKDF(t)
	dir := t.TempDir()
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	save(t, store, 0, testPayload)
	original := readVault(t, dir)
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 32, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	_, err := store.Save(1, []byte(testPayload))
	_, rotationErr := store.EnablePassphrase(testPassphrase)
	if restoreErr := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	requireError(t, err, syscall.EFBIG, keyHex)
	requireError(t, rotationErr, syscall.EFBIG, keyHex, testPassphrase)
	if store.IsLocked() || store.KeyMode() != KeyModeVaultKey {
		t.Fatal("failed rotation changed the active key")
	}
	if !bytes.Equal(original, readVault(t, dir)) {
		t.Fatal("partial write replaced the previous snapshot")
	}
	if payload, version, exists, err := store.Load(); string(payload) != testPayload || version != 1 || !exists || err != nil {
		t.Fatal("previous snapshot is no longer readable")
	}
}
