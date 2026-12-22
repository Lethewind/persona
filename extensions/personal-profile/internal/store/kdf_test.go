package store

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

const testPassphrase = " 书架上的第八本书 "

func fastKDF(t *testing.T) {
	t.Helper()
	previous := defaultKDF
	defaultKDF = kdfParams{Time: 1, Memory: 64, Threads: 1}
	t.Cleanup(func() { defaultKDF = previous })
}

func TestProductionPassphraseEnvelope(t *testing.T) {
	key, err := newPassphraseKey(testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	state := snapshot{version: 1, payload: []byte(testPayload)}
	rand.Read(state.id[:])
	rand.Read(state.dek[:])
	raw, err := state.encode(key)
	if err != nil {
		t.Fatal(err)
	}
	if raw[8] != 2 || raw[33] != 0x13 || bytes.Equal(raw[34:50], make([]byte, 16)) ||
		binary.BigEndian.Uint32(raw[50:]) != 3 || binary.BigEndian.Uint32(raw[54:]) != 64*1024 || raw[58] != 4 {
		t.Fatal("unexpected Argon2id wire parameters")
	}
	got, _, err := decodePassphrase(raw, testPassphrase)
	if err != nil || got.dek != state.dek || string(got.payload) != testPayload {
		t.Fatal("passphrase envelope did not round trip")
	}
	for _, offset := range []int{50, 54, 58} {
		damaged := bytes.Clone(raw)
		damaged[offset] = 0xff
		_, _, err := decodePassphrase(damaged, testPassphrase)
		requireError(t, err, ErrCorruptedVault, testPassphrase)
	}
}

func TestPassphraseHeaderAuthenticatedByBothKeys(t *testing.T) {
	fastKDF(t)
	key, err := newPassphraseKey(testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	state := snapshot{version: 3, payload: []byte(testPayload)}
	rand.Read(state.id[:])
	rand.Read(state.dek[:])
	raw, err := state.encode(key)
	if err != nil {
		t.Fatal(err)
	}
	for offset := range raw {
		requireRejected(t, key, raw[:offset], ErrCorruptedVault, testPassphrase)
	}
	for _, offset := range []int{9, 32, 34, 49, 53, 57, 58} {
		modified := bytes.Clone(raw)
		modified[offset]++
		requireRejected(t, key, modified, ErrInvalidKey, testPassphrase)
		wrapper, err := newGCM(key.material)
		if err != nil {
			t.Fatal(err)
		}
		copy(modified[59:], wrapper.Seal(nil, nil, state.dek[:], modified[:59]))
		got, err := decodeEnvelope(key, modified)
		requireError(t, err, ErrCorruptedVault, testPassphrase)
		if got != nil || errors.Is(err, ErrInvalidKey) {
			t.Fatalf("expected the payload tag to reject the changed header at %d", offset)
		}
	}
	for _, invalid := range []string{"", "\t        ", "短密码", "1234567", strings.Repeat("a", 1025)} {
		_, err := newPassphraseKey(invalid)
		requireError(t, err, ErrInvalidPassphrase, invalid)
	}
	_, _, err = decodePassphrase(raw, strings.TrimSpace(testPassphrase))
	requireError(t, err, ErrInvalidKey, testPassphrase)
}
