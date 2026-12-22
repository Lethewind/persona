package store

import (
	"bytes"
	"crypto/rand"
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

var ErrInvalidPassphrase = errors.New("passphrase must contain at least 8 characters, not be blank and fit in 1024 bytes")

type kdfParams struct {
	Time    uint32
	Memory  uint32
	Threads uint8
}

var defaultKDF = kdfParams{Time: 3, Memory: 64 * 1024, Threads: 4}

type passphraseHeader struct {
	Version uint8
	Salt    [16]byte
	Params  kdfParams
}

func (kdf passphraseHeader) valid() bool {
	params := kdf.Params
	return kdf.Version == argon2.Version &&
		params.Time >= defaultKDF.Time && params.Time <= 6 &&
		params.Memory >= defaultKDF.Memory && params.Memory <= 128*1024 &&
		params.Threads >= defaultKDF.Threads && params.Threads <= 8
}

func newPassphraseKey(passphrase string) (wrappingKey, error) {
	kdf := passphraseHeader{Version: argon2.Version, Params: defaultKDF}
	rand.Read(kdf.Salt[:])
	return kdf.derive(passphrase)
}

func (kdf passphraseHeader) derive(passphrase string) (wrappingKey, error) {
	if len(passphrase) > 1024 || utf8.RuneCountInString(passphrase) < 8 || strings.TrimSpace(passphrase) == "" {
		return wrappingKey{}, ErrInvalidPassphrase
	}
	password := []byte(passphrase)
	defer clear(password)
	params := kdf.Params
	key := argon2.IDKey(password, kdf.Salt[:], params.Time, params.Memory, params.Threads, keySize)
	return wrappingKey{mode: KeyModePassphrase, kdf: kdf, material: key}, nil
}

func decodePassphrase(raw []byte, passphrase string) (*snapshot, wrappingKey, error) {
	meta, err := readHeader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, wrappingKey{}, err
	}
	if meta.KeyMode != KeyModePassphrase {
		return nil, wrappingKey{}, ErrKeyMode
	}
	key, err := meta.kdf.derive(passphrase)
	if err != nil {
		return nil, wrappingKey{}, err
	}
	state, err := meta.decrypt(key, raw)
	if err != nil {
		key.wipe()
		return nil, wrappingKey{}, err
	}
	return state, key, nil
}
