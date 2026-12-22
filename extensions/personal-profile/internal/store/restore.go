package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type BackupInfo struct {
	VaultID       string
	FormatVersion uint32
	Version       uint64
	SizeBytes     int64
	SHA256        string
}

func backupInfo(raw []byte, state *snapshot) BackupInfo {
	digest := sha256.Sum256(raw)
	return BackupInfo{
		VaultID:       hex.EncodeToString(state.id[:]),
		FormatVersion: formatVersion,
		Version:       state.version,
		SizeBytes:     int64(len(raw)),
		SHA256:        hex.EncodeToString(digest[:]),
	}
}

func (store *Store) exportBackup() ([]byte, BackupInfo, error) {
	if store.key.material == nil {
		return nil, BackupInfo{}, ErrLocked
	}
	raw, err := readVaultFile(store.path)
	if err != nil {
		return nil, BackupInfo{}, err
	}
	state, err := decodeEnvelope(store.key, raw)
	if err != nil {
		return nil, BackupInfo{}, err
	}
	defer state.wipe()
	if state.id != store.id {
		return nil, BackupInfo{}, ErrCorruptedVault
	}
	return raw, backupInfo(raw, state), nil
}

func (store *Store) ExportBackup() ([]byte, BackupInfo, error) {
	fileMu.RLock()
	defer fileMu.RUnlock()
	return store.exportBackup()
}

func (store *Store) ExportBackupFile(path string) (BackupInfo, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	raw, info, err := store.exportBackup()
	if err != nil {
		return BackupInfo{}, err
	}
	if err := writeAtomic(path, raw); err != nil {
		return BackupInfo{}, err
	}
	return info, nil
}

func (cred credential) decodeBackup(raw []byte) (*snapshot, error) {
	if cred.mode == KeyModePassphrase {
		state, key, err := decodePassphrase(raw, cred.secret)
		key.wipe()
		return state, err
	}
	key, err := parseKey(cred.secret)
	if err != nil {
		return nil, err
	}
	defer key.wipe()
	return decodeEnvelope(key, raw)
}

func VerifyBackup(raw []byte, backupKeyHex string) (BackupInfo, error) {
	return credential{KeyModeVaultKey, backupKeyHex}.verify(raw)
}

func VerifyBackupWithPassphrase(raw []byte, passphrase string) (BackupInfo, error) {
	return credential{KeyModePassphrase, passphrase}.verify(raw)
}

func (cred credential) verify(raw []byte) (BackupInfo, error) {
	state, err := cred.decodeBackup(raw)
	if err != nil {
		return BackupInfo{}, err
	}
	defer state.wipe()
	return backupInfo(raw, state), nil
}

func VerifyBackupFile(path, backupKeyHex string) (BackupInfo, error) {
	return credential{KeyModeVaultKey, backupKeyHex}.verifyFile(path)
}

func VerifyBackupFileWithPassphrase(path, passphrase string) (BackupInfo, error) {
	return credential{KeyModePassphrase, passphrase}.verifyFile(path)
}

func (cred credential) verifyFile(path string) (BackupInfo, error) {
	raw, err := readVaultFile(path)
	if err != nil {
		return BackupInfo{}, err
	}
	return cred.verify(raw)
}

func RestoreToNewDir(dataDir, backupPath, backupKeyHex string) (BackupInfo, error) {
	return credential{KeyModeVaultKey, backupKeyHex}.restoreToNewDir(dataDir, backupPath)
}

func RestoreToNewDirWithPassphrase(dataDir, backupPath, passphrase string) (BackupInfo, error) {
	return credential{KeyModePassphrase, passphrase}.restoreToNewDir(dataDir, backupPath)
}

func (cred credential) restoreToNewDir(dataDir, backupPath string) (BackupInfo, error) {
	raw, err := readVaultFile(backupPath)
	if err != nil {
		return BackupInfo{}, err
	}
	info, err := cred.verify(raw)
	if err != nil {
		return BackupInfo{}, err
	}
	if err := installBackup(dataDir, raw, false); err != nil {
		return BackupInfo{}, err
	}
	return info, nil
}

func RestoreBackup(dataDir string, raw []byte, backupKeyHex, vaultKeyHex string) (BackupInfo, error) {
	return restoreBackup(dataDir, raw, credential{KeyModeVaultKey, backupKeyHex}, credential{KeyModeVaultKey, vaultKeyHex})
}

func RestoreBackupWithPassphrase(dataDir string, raw []byte, backupPassphrase, newPassphrase string) (BackupInfo, error) {
	return restoreBackup(dataDir, raw, credential{KeyModePassphrase, backupPassphrase}, credential{KeyModePassphrase, newPassphrase})
}

func RestorePassphraseBackupToVaultKey(dataDir string, raw []byte, backupPassphrase, vaultKeyHex string) (BackupInfo, error) {
	return restoreBackup(dataDir, raw, credential{KeyModePassphrase, backupPassphrase}, credential{KeyModeVaultKey, vaultKeyHex})
}

func RestoreVaultKeyBackupToPassphrase(dataDir string, raw []byte, backupKeyHex, newPassphrase string) (BackupInfo, error) {
	return restoreBackup(dataDir, raw, credential{KeyModeVaultKey, backupKeyHex}, credential{KeyModePassphrase, newPassphrase})
}

func restoreBackup(dataDir string, raw []byte, source, target credential) (BackupInfo, error) {
	state, err := source.decodeBackup(raw)
	if err != nil {
		return BackupInfo{}, err
	}
	defer state.wipe()
	sameKey := source.mode == KeyModeVaultKey && target.mode == KeyModeVaultKey && strings.EqualFold(source.secret, target.secret)
	if source != target && !sameKey {
		key, err := target.newKey()
		if err != nil {
			return BackupInfo{}, err
		}
		defer key.wipe()
		raw, err = state.reencrypt(key)
		if err != nil {
			return BackupInfo{}, err
		}
	}
	if err := installBackup(dataDir, raw, true); err != nil {
		return BackupInfo{}, err
	}
	return backupInfo(raw, state), nil
}

func installBackup(dataDir string, raw []byte, replace bool) error {
	fileMu.Lock()
	defer fileMu.Unlock()
	path := filepath.Join(dataDir, "vault.pv")
	info, err := os.Lstat(path)
	if err == nil {
		if !replace {
			return ErrVaultExists
		}
		if !info.Mode().IsRegular() {
			return ErrCorruptedVault
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := prepareDir(dataDir); err != nil {
		return err
	}
	return writeAtomic(path, raw)
}
