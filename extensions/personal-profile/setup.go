package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
)

type keyStatus int

const (
	keyMissing keyStatus = iota
	keyInvalid
	keyReady
)

type vaultStatus int

const (
	vaultMissingKey vaultStatus = iota
	vaultLockedMissingKey
	vaultLockedPassphrase
	vaultInvalidKey
	vaultWrongKeyOrCorrupted
	vaultUnsupportedFormat
	vaultIOError
	vaultReady
)

var (
	keyFormat    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	deviceFormat = regexp.MustCompile(`^dev_[0-9a-f]{12}$`)
)

func checkKey(value string) keyStatus {
	if value == "" {
		return keyMissing
	}
	if !keyFormat.MatchString(value) {
		return keyInvalid
	}
	return keyReady
}

func isTrustedDevice(deviceID string) bool {
	return deviceFormat.MatchString(deviceID)
}

type openResult struct {
	status      vaultStatus
	vaultExists bool
	store       *store.Store
	service     *vault.Service
}

// Only a new vault (or an explicit switch out of passphrase mode) can
// provision a key. A replacement key cannot recover existing ciphertext.
func resolveKey(ctx context.Context, manual string, hub *ext.Hub, create bool) string {
	if checkKey(manual) == keyReady || hub == nil {
		return manual
	}
	secrets := hub.Secrets()
	entry, err := secrets.Get(ctx, "vault_key")
	if err != nil {
		return ""
	}
	if entry.Exists || !create {
		return entry.Value
	}
	var key [32]byte
	rand.Read(key[:])
	candidate := hex.EncodeToString(key[:])
	result, err := secrets.PutIfAbsent(ctx, "vault_key", candidate)
	if err != nil {
		return ""
	}
	if result.Created {
		return candidate
	}
	entry, err = secrets.Get(ctx, "vault_key")
	if err != nil || !entry.Exists {
		return ""
	}
	return entry.Value
}

// openVault opens the encrypted vault strictly fail-closed.
// It inspects whether vault.pv already exists before touching the filesystem, never creates or overwrites
// ciphertext when the key is missing/invalid/wrong or the file is corrupted, and verifies snapshot integrity.
// When vault.pv is protected by an Argon2id master passphrase, it opens in a locked state without requiring vault_key.
func openVault(ctx context.Context, dataDir, keyHex string, hub *ext.Hub) openResult {
	var vaultExists bool
	if dataDir != "" {
		if _, err := os.Lstat(filepath.Join(dataDir, "vault.pv")); err == nil {
			vaultExists = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return openResult{status: vaultIOError}
		}
	}
	if vaultExists {
		probe, err := store.Probe(dataDir)
		if err != nil {
			return openResult{status: classifyStoreError(err), vaultExists: true}
		}
		if probe.Exists && probe.KeyMode == store.KeyModePassphrase {
			st, err := store.OpenLocked(dataDir)
			if err != nil {
				return openResult{status: classifyStoreError(err), vaultExists: true}
			}
			return openResult{status: vaultLockedPassphrase, vaultExists: true, store: st}
		}
	}
	keyHex = resolveKey(ctx, keyHex, hub, !vaultExists && dataDir != "")
	switch checkKey(keyHex) {
	case keyMissing:
		if vaultExists {
			return openResult{status: vaultLockedMissingKey, vaultExists: true}
		}
		return openResult{status: vaultMissingKey}
	case keyInvalid:
		return openResult{status: vaultInvalidKey, vaultExists: vaultExists}
	}
	if dataDir == "" {
		return openResult{status: vaultIOError, vaultExists: vaultExists}
	}
	st, err := store.Open(dataDir, keyHex)
	if err != nil {
		if errors.Is(err, store.ErrPassphraseRequired) {
			if locked, lerr := store.OpenLocked(dataDir); lerr == nil {
				return openResult{status: vaultLockedPassphrase, vaultExists: true, store: locked}
			}
		}
		return openResult{status: classifyStoreError(err), vaultExists: vaultExists}
	}
	svc := vault.NewService(st)
	if _, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI}); err != nil {
		return openResult{status: classifyStoreError(err), vaultExists: vaultExists}
	}
	return openResult{status: vaultReady, vaultExists: vaultExists, store: st, service: svc}
}

func classifyStoreError(err error) vaultStatus {
	switch {
	case errors.Is(err, store.ErrPassphraseRequired), errors.Is(err, store.ErrLocked):
		return vaultLockedPassphrase
	case errors.Is(err, store.ErrUnsupportedFormat):
		return vaultUnsupportedFormat
	case errors.Is(err, store.ErrInvalidKey), errors.Is(err, store.ErrCorruptedVault), errors.Is(err, vault.ErrInvalid):
		return vaultWrongKeyOrCorrupted
	default:
		return vaultIOError
	}
}

func isConflictError(err error) bool {
	return errors.Is(err, vault.ErrConflict) || errors.Is(err, store.ErrVersionConflict)
}
