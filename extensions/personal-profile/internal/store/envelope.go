package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
)

type KeyMode uint8

const (
	formatVersion     uint32  = 1
	KeyModeVaultKey   KeyMode = 1
	KeyModePassphrase KeyMode = 2
	keySize                   = 32
	gcmOverhead               = 12 + 16
)

var (
	ErrMissingKey         = errors.New("missing vault key")
	ErrInvalidKey         = errors.New("invalid vault key")
	ErrCorruptedVault     = errors.New("corrupted vault")
	ErrUnsupportedFormat  = errors.New("unsupported vault format")
	ErrPassphraseRequired = errors.New("vault requires a passphrase")
	ErrKeyMode            = errors.New("unexpected vault key mode")
)

var magic = [4]byte{'P', 'V', 'L', 'T'}

type header struct {
	Magic   [4]byte
	Format  uint32
	KeyMode KeyMode
	ID      [16]byte
	Version uint64
}

type envelopeHeader struct {
	header
	kdf passphraseHeader
}

type wrappingKey struct {
	mode     KeyMode
	kdf      passphraseHeader
	material []byte
}

func (key *wrappingKey) wipe() {
	clear(key.material)
	*key = wrappingKey{mode: key.mode}
}

type snapshot struct {
	id      [16]byte
	version uint64
	dek     [keySize]byte
	payload []byte
}

func (state *snapshot) wipe() {
	clear(state.dek[:])
	clear(state.payload)
}

func parseKey(keyHex string) (wrappingKey, error) {
	if keyHex == "" {
		return wrappingKey{}, ErrMissingKey
	}
	if len(keyHex) != 2*keySize {
		return wrappingKey{}, ErrInvalidKey
	}
	key, err := hex.DecodeString(keyHex)
	if err != nil {
		clear(key)
		return wrappingKey{}, ErrInvalidKey
	}
	return wrappingKey{mode: KeyModeVaultKey, material: key}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (state *snapshot) encode(key wrappingKey) ([]byte, error) {
	meta := header{
		Magic: magic, Format: formatVersion, KeyMode: key.mode,
		ID: state.id, Version: state.version,
	}
	aad, err := binary.Append(nil, binary.BigEndian, meta)
	if err == nil && key.mode == KeyModePassphrase {
		aad, err = binary.Append(aad, binary.BigEndian, key.kdf)
	}
	if err != nil {
		return nil, err
	}
	wrapper, err := newGCM(key.material)
	if err != nil {
		return nil, err
	}
	dataKey, err := newGCM(state.dek[:])
	if err != nil {
		return nil, err
	}
	wrapped := wrapper.Seal(nil, nil, state.dek[:], aad)
	sealed := dataKey.Seal(nil, nil, state.payload, aad)
	return slices.Concat(aad, wrapped, sealed), nil
}

func (meta envelopeHeader) size() int {
	size := binary.Size(meta.header)
	if meta.KeyMode == KeyModePassphrase {
		size += binary.Size(meta.kdf)
	}
	return size
}

func readHeader(reader io.Reader, size int64) (envelopeHeader, error) {
	var meta envelopeHeader
	if err := binary.Read(reader, binary.BigEndian, &meta.header); err != nil || meta.Magic != magic {
		return envelopeHeader{}, ErrCorruptedVault
	}
	if meta.Format != formatVersion {
		return envelopeHeader{}, ErrUnsupportedFormat
	}
	switch meta.KeyMode {
	case KeyModeVaultKey:
	case KeyModePassphrase:
		if err := binary.Read(reader, binary.BigEndian, &meta.kdf); err != nil || !meta.kdf.valid() {
			return envelopeHeader{}, ErrCorruptedVault
		}
	default:
		return envelopeHeader{}, ErrCorruptedVault
	}
	if meta.Version == 0 || meta.ID == [16]byte{} || size < int64(meta.size()+keySize+2*gcmOverhead) {
		return envelopeHeader{}, ErrCorruptedVault
	}
	return meta, nil
}

func decodeEnvelope(key wrappingKey, raw []byte) (*snapshot, error) {
	meta, err := readHeader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	return meta.decrypt(key, raw)
}

func (meta envelopeHeader) decrypt(key wrappingKey, raw []byte) (*snapshot, error) {
	if key.mode != meta.KeyMode {
		if meta.KeyMode == KeyModePassphrase {
			return nil, ErrPassphraseRequired
		}
		return nil, ErrKeyMode
	}
	wrapper, err := newGCM(key.material)
	if err != nil {
		return nil, err
	}
	size := meta.size()
	start := size + keySize + wrapper.Overhead()
	aad := raw[:size]
	dek, err := wrapper.Open(nil, nil, raw[size:start], aad)
	if err != nil {
		return nil, fmt.Errorf("%w or %w", ErrInvalidKey, ErrCorruptedVault)
	}
	defer clear(dek)
	dataKey, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	payload, err := dataKey.Open(nil, nil, raw[start:], aad)
	if err != nil {
		return nil, ErrCorruptedVault
	}
	return &snapshot{id: meta.ID, version: meta.Version, dek: [keySize]byte(dek), payload: payload}, nil
}
