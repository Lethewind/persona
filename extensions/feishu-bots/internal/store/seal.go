package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const sealedPrefix = "sealed:v1:"

// SecretKeyName is the hub-managed secret key declared in permissions.secrets.
const SecretKeyName = "bot_secrets_key"

// SecretProvider abstracts Persona Hub's managed secrets RPC (ext.Secrets).
// PutIfAbsent MUST propagate the hub's `created` flag so concurrent first-time
// provisioning can distinguish the winner from a loser that must re-read the stored key.
type SecretProvider interface {
	Get(ctx context.Context, key string) (exists bool, value string, err error)
	PutIfAbsent(ctx context.Context, key, value string) (created bool, err error)
}

// IsSealed reports whether value is an encrypted "sealed:v1:..." ciphertext.
func IsSealed(value string) bool {
	return strings.HasPrefix(value, sealedPrefix)
}

// KeyRing encrypts/decrypts bot credentials with AES-256-GCM using a 32-byte key
// provisioned via Persona Hub's managed secrets store (never stored in state.json).
type KeyRing struct {
	aead cipher.AEAD
}

// NewKeyRing constructs an AES-256-GCM KeyRing from a 64-char hex key.
func NewKeyRing(hexKey string) (*KeyRing, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("store: bot_secrets_key must be a 64-character hex string (32 bytes)")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &KeyRing{aead: aead}, nil
}

// EnsureKeyRing fetches or provisions the 32-byte AES-GCM key in Persona Hub's managed secrets store.
// When PutIfAbsent returns created=false (another caller won the race), it re-reads and uses the
// hub-stored winner rather than the discarded local candidate.
func EnsureKeyRing(ctx context.Context, provider SecretProvider, fallbackHex string) (*KeyRing, error) {
	if strings.TrimSpace(fallbackHex) != "" {
		return NewKeyRing(fallbackHex)
	}
	if provider == nil {
		return nil, nil
	}
	exists, val, err := provider.Get(ctx, SecretKeyName)
	if err != nil {
		return nil, fmt.Errorf("store: read managed secret %s: %w", SecretKeyName, err)
	}
	if exists && strings.TrimSpace(val) != "" {
		return NewKeyRing(val)
	}

	var buf [32]byte
	if _, rerr := io.ReadFull(rand.Reader, buf[:]); rerr != nil {
		return nil, rerr
	}
	candidate := hex.EncodeToString(buf[:])
	created, perr := provider.PutIfAbsent(ctx, SecretKeyName, candidate)
	if perr != nil {
		return nil, fmt.Errorf("store: provision managed secret %s: %w", SecretKeyName, perr)
	}
	if created {
		return NewKeyRing(candidate)
	}

	// Lost a concurrent PutIfAbsent race: read back the winning key stored by the hub.
	exists2, winner, err2 := provider.Get(ctx, SecretKeyName)
	if err2 != nil {
		return nil, fmt.Errorf("store: re-read winning secret %s: %w", SecretKeyName, err2)
	}
	if !exists2 || strings.TrimSpace(winner) == "" {
		return nil, fmt.Errorf("store: managed secret %s not created and not present on re-read", SecretKeyName)
	}
	return NewKeyRing(winner)
}

// Seal encrypts plaintext into "sealed:v1:<base64(nonce||ciphertext)>".
// Already-sealed values are preserved unchanged.
func (k *KeyRing) Seal(plaintext string) (string, error) {
	if plaintext == "" || IsSealed(plaintext) {
		return plaintext, nil
	}
	if k == nil || k.aead == nil {
		return "", errors.New("store: sealing key unavailable (grant permissions.secrets for bot_secrets_key)")
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := k.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return sealedPrefix + base64.StdEncoding.EncodeToString(ct), nil
}

// Open decrypts a sealed string. Plaintext values without sealedPrefix are returned as-is for migration.
func (k *KeyRing) Open(value string) (string, error) {
	if value == "" || !IsSealed(value) {
		return value, nil
	}
	if k == nil || k.aead == nil {
		return "", errors.New("store: cannot decrypt sealed secret without bot_secrets_key")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, sealedPrefix))
	if err != nil {
		return "", fmt.Errorf("store: decode sealed secret: %w", err)
	}
	ns := k.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("store: truncated sealed secret")
	}
	pt, err := k.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("store: open sealed secret: %w", err)
	}
	return string(pt), nil
}

// HasKeyRing reports whether a KeyRing is currently loaded.
func (s *Store) HasKeyRing() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.keyring != nil
}

// HasSealedSecrets reports whether any stored bot carries credentials that need unlocking.
func (s *Store) HasSealedSecrets() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, b := range s.data.Bots {
		if b.AppSecret != "" || b.Meeting.CalendarUserToken != "" {
			return true
		}
	}
	return false
}

// BotSecretError returns the recorded decryption/key error for botID, if quarantined.
func (s *Store) BotSecretError(botID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.secretErrs == nil {
		return ""
	}
	return s.secretErrs[botID]
}

// SetKeyRing attaches an AES-256-GCM KeyRing to s, decrypting any sealed credentials on disk
// and immediately re-sealing any legacy plaintext credentials.
// If any bot's ciphertext fails to decrypt, that bot is quarantined with an explicit error
// (never silently started with ciphertext) and a combined error is returned to the caller.
func (s *Store) SetKeyRing(kr *KeyRing) error {
	if kr == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyring = kr
	s.secretErrs = map[string]string{}
	dirty := false
	var errs []error
	for id, b := range s.data.Bots {
		var botErrs []string
		if IsSealed(b.AppSecret) {
			pt, err := kr.Open(b.AppSecret)
			if err != nil {
				botErrs = append(botErrs, "app_secret: "+err.Error())
			} else {
				b.AppSecret = pt
			}
		} else if b.AppSecret != "" {
			dirty = true
		}
		if IsSealed(b.Meeting.CalendarUserToken) {
			pt, err := kr.Open(b.Meeting.CalendarUserToken)
			if err != nil {
				botErrs = append(botErrs, "calendar_user_token: "+err.Error())
			} else {
				b.Meeting.CalendarUserToken = pt
			}
		} else if b.Meeting.CalendarUserToken != "" {
			dirty = true
		}
		if len(botErrs) > 0 {
			msg := strings.Join(botErrs, "; ")
			s.secretErrs[id] = msg
			errs = append(errs, fmt.Errorf("bot %q credentials locked: %s", id, msg))
		}
		s.data.Bots[id] = b
	}
	if dirty {
		if serr := s.saveLocked(); serr != nil {
			errs = append(errs, serr)
		}
	}
	return errors.Join(errs...)
}

// marshalSealedStateLocked returns JSON bytes where AppSecret and CalendarUserToken are sealed.
// Already-sealed ciphertexts pass through unchanged even when s.keyring is nil so unrelated
// mutations (permits, sessions, rules, deleting another bot) continue to persist cleanly,
// while any new plaintext secret still fails closed if no KeyRing is loaded.
func (s *Store) marshalSealedStateLocked() ([]byte, error) {
	copyState := s.data
	copyState.Bots = make(map[string]BotConfig, len(s.data.Bots))
	for id, b := range s.data.Bots {
		if b.AppSecret != "" && !IsSealed(b.AppSecret) {
			if s.keyring == nil {
				return nil, errors.New("store: refusing to persist plaintext app_secret without bot_secrets_key")
			}
			sealed, err := s.keyring.Seal(b.AppSecret)
			if err != nil {
				return nil, err
			}
			b.AppSecret = sealed
		}
		if b.Meeting.CalendarUserToken != "" && !IsSealed(b.Meeting.CalendarUserToken) {
			if s.keyring == nil {
				return nil, errors.New("store: refusing to persist plaintext calendar_user_token without bot_secrets_key")
			}
			sealed, err := s.keyring.Seal(b.Meeting.CalendarUserToken)
			if err != nil {
				return nil, err
			}
			b.Meeting.CalendarUserToken = sealed
		}
		copyState.Bots[id] = b
	}
	return json.MarshalIndent(copyState, "", "  ")
}
