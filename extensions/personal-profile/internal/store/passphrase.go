package store

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"math"
	"os"
	"path/filepath"
)

func OpenLocked(dataDir string) (*Store, error) {
	fileMu.RLock()
	defer fileMu.RUnlock()
	path := filepath.Join(dataDir, "vault.pv")
	meta, err := probeHeader(path)
	if err != nil {
		return nil, err
	}
	if meta.KeyMode != KeyModePassphrase {
		return nil, ErrKeyMode
	}
	return &Store{path: path, id: meta.ID, key: wrappingKey{mode: meta.KeyMode}, syncDir: (*os.File).Sync}, nil
}

func OpenWithPassphrase(dataDir, passphrase string) (*Store, error) {
	store, err := OpenLocked(dataDir)
	if err != nil {
		return nil, err
	}
	if err := store.Unlock(passphrase); err != nil {
		return nil, err
	}
	return store, nil
}

func (store *Store) KeyMode() KeyMode {
	fileMu.RLock()
	defer fileMu.RUnlock()
	return store.key.mode
}

func (store *Store) IsLocked() bool {
	fileMu.RLock()
	defer fileMu.RUnlock()
	return store.key.material == nil
}

func (store *Store) Lock() {
	fileMu.Lock()
	defer fileMu.Unlock()
	store.key.wipe()
}

func (store *Store) Unlock(passphrase string) error {
	fileMu.Lock()
	defer fileMu.Unlock()
	if store.key.mode != KeyModePassphrase {
		return ErrKeyMode
	}
	raw, err := readVaultFile(store.path)
	if err != nil {
		return err
	}
	state, key, err := decodePassphrase(raw, passphrase)
	if err != nil {
		return err
	}
	defer state.wipe()
	if state.id != store.id {
		key.wipe()
		return ErrCorruptedVault
	}
	if err := secureVault(store.path); err != nil {
		key.wipe()
		return err
	}
	store.key.wipe()
	store.key = key
	return nil
}

func (store *Store) EnablePassphrase(passphrase string) (uint64, error) {
	return store.rotate(credential{mode: KeyModeVaultKey}, credential{KeyModePassphrase, passphrase})
}

func (store *Store) ChangePassphrase(currentPassphrase, newPassphrase string) (uint64, error) {
	return store.rotate(credential{KeyModePassphrase, currentPassphrase}, credential{KeyModePassphrase, newPassphrase})
}

func (store *Store) DisablePassphrase(currentPassphrase, vaultKeyHex string) (uint64, error) {
	return store.rotate(credential{KeyModePassphrase, currentPassphrase}, credential{KeyModeVaultKey, vaultKeyHex})
}

type credential struct {
	mode   KeyMode
	secret string
}

func (cred credential) newKey() (wrappingKey, error) {
	if cred.mode == KeyModePassphrase {
		return newPassphraseKey(cred.secret)
	}
	return parseKey(cred.secret)
}

func (state *snapshot) reencrypt(key wrappingKey) ([]byte, error) {
	clear(state.dek[:])
	rand.Read(state.dek[:])
	return state.encode(key)
}

func (store *Store) rotate(current, replacement credential) (uint64, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	if store.key.material == nil {
		return 0, ErrLocked
	}
	if store.key.mode != current.mode {
		return 0, ErrKeyMode
	}
	state, err := store.read()
	if err != nil {
		return 0, err
	}
	if state == nil {
		return 0, os.ErrNotExist
	}
	defer state.wipe()
	if state.id != store.id || state.version == math.MaxUint64 {
		return 0, ErrVersionConflict
	}
	if current.mode == KeyModePassphrase {
		provided, err := store.key.kdf.derive(current.secret)
		if err != nil {
			return 0, err
		}
		match := subtle.ConstantTimeCompare(provided.material, store.key.material)
		provided.wipe()
		if match != 1 {
			return 0, ErrInvalidKey
		}
	}
	next, err := replacement.newKey()
	if err != nil {
		return 0, err
	}
	state.version++
	raw, err := state.reencrypt(next)
	if err == nil {
		err = writeAtomicWithSync(store.path, raw, store.syncDir)
	}
	if err != nil && !errors.Is(err, errReplaced) {
		next.wipe()
		return 0, err
	}
	store.key.wipe()
	store.key = next
	return state.version, err
}
