package dr

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/secretkey"
	"golang.org/x/crypto/argon2"
)

const (
	archiveMagic      = "PSDR0001"
	archiveVersion    = 1
	kdfHKDFSHA256     = 1
	kdfArgon2id       = 2
	headerSize        = 56
	saltSize          = 16
	nonceSize         = 12
	gcmTagSize        = 16
	defaultChunkSize  = 1 << 20
	minChunkSize      = 4 << 10
	maxChunkSize      = 16 << 20
	argonDefaultTime  = 3
	argonDefaultMemKB = 64 * 1024
	argonDefaultPar   = 4
	hkdfArchiveInfo   = "persona-dr-archive-v1"
	chunkFlagContinue = 0
	chunkFlagFinal    = 1
)

type keySpec struct{ keyFile, passphraseEnv string }

func (k keySpec) validate() error {
	if (k.keyFile != "") == (k.passphraseEnv != "") {
		return errors.New("provide exactly one of --key-file or --passphrase-env")
	}
	return nil
}

func (k keySpec) verifyReadable() error {
	if err := k.validate(); err != nil {
		return err
	}
	if k.keyFile != "" {
		raw, err := readKeyFile0600(k.keyFile)
		if err != nil {
			return err
		}
		clear(raw)
		return nil
	}
	val, ok := os.LookupEnv(k.passphraseEnv)
	if !ok || val == "" {
		return fmt.Errorf("passphrase environment variable %s is unset or empty", k.passphraseEnv)
	}
	return nil
}

func readKeyFile0600(keyPath string) ([]byte, error) {
	info, err := os.Lstat(keyPath)
	if err != nil {
		return nil, fmt.Errorf("stat key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("DR key file must be a regular mode-0600 file")
	}
	f, err := os.Open(keyPath)
	if err != nil {
		return nil, fmt.Errorf("open key file: %w", err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() ||
		(runtime.GOOS != "windows" && opened.Mode().Perm()&0o077 != 0) {
		return nil, errors.New("DR key file must be a regular mode-0600 file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, secretkey.Size+1))
	if err != nil {
		return nil, fmt.Errorf("read key file: %w", err)
	}
	if len(raw) != secretkey.Size {
		clear(raw)
		return nil, errors.New("DR key file must hold exactly 32 raw bytes")
	}
	return raw, nil
}

type archiveHeader struct {
	raw                       [headerSize]byte
	version, kdf              uint8
	chunkSize                 uint32
	kdfTime, kdfMemKB, kdfPar uint32
	salt                      [saltSize]byte
	baseNonce                 [nonceSize]byte
}

func decodeHeader(raw []byte) (archiveHeader, error) {
	if len(raw) != headerSize || !bytes.Equal(raw[:8], []byte(archiveMagic)) {
		return archiveHeader{}, errors.New("invalid or truncated PSDR0001 archive header")
	}
	var h archiveHeader
	copy(h.raw[:], raw)
	h.version, h.kdf = raw[8], raw[9]
	if h.version != archiveVersion || raw[10] != 0 || raw[11] != 0 {
		return archiveHeader{}, errors.New("unsupported or corrupted PSDR0001 header")
	}
	h.chunkSize = binary.BigEndian.Uint32(raw[12:16])
	h.kdfTime = binary.BigEndian.Uint32(raw[16:20])
	h.kdfMemKB = binary.BigEndian.Uint32(raw[20:24])
	h.kdfPar = binary.BigEndian.Uint32(raw[24:28])
	if h.chunkSize < minChunkSize || h.chunkSize > maxChunkSize {
		return archiveHeader{}, fmt.Errorf("invalid PSDR chunk size %d", h.chunkSize)
	}
	switch h.kdf {
	case kdfHKDFSHA256:
		if h.kdfTime != 0 || h.kdfMemKB != 0 || h.kdfPar != 0 {
			return archiveHeader{}, errors.New("invalid HKDF header parameters")
		}
	case kdfArgon2id:
		if h.kdfTime < 1 || h.kdfTime > 16 || h.kdfMemKB < 1024 || h.kdfMemKB > 512*1024 || h.kdfPar < 1 || h.kdfPar > 16 {
			return archiveHeader{}, errors.New("invalid Argon2id header parameters")
		}
	default:
		return archiveHeader{}, fmt.Errorf("unsupported PSDR KDF %d", h.kdf)
	}
	copy(h.salt[:], raw[28:44])
	copy(h.baseNonce[:], raw[44:56])
	return h, nil
}

func deriveDEK(spec keySpec, h archiveHeader) ([]byte, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	switch h.kdf {
	case kdfHKDFSHA256:
		if spec.keyFile == "" {
			return nil, errors.New("archive requires --key-file (HKDF-SHA256)")
		}
		master, err := readKeyFile0600(spec.keyFile)
		if err != nil {
			return nil, err
		}
		defer clear(master)
		return hkdf.Key(sha256.New, master, h.salt[:], hkdfArchiveInfo, secretkey.Size)
	case kdfArgon2id:
		if spec.passphraseEnv == "" {
			return nil, errors.New("archive requires --passphrase-env (Argon2id)")
		}
		val, ok := os.LookupEnv(spec.passphraseEnv)
		if !ok || val == "" {
			return nil, fmt.Errorf("passphrase environment variable %s is unset or empty", spec.passphraseEnv)
		}
		pass := []byte(val)
		defer clear(pass)
		return argon2.IDKey(pass, h.salt[:], h.kdfTime, h.kdfMemKB, uint8(h.kdfPar), secretkey.Size), nil
	default:
		return nil, fmt.Errorf("unsupported KDF %d", h.kdf)
	}
}

func newEncryptHeader(spec keySpec, chunkSize uint32) (archiveHeader, error) {
	if err := spec.validate(); err != nil {
		return archiveHeader{}, err
	}
	if chunkSize == 0 {
		chunkSize = defaultChunkSize
	}
	if chunkSize < minChunkSize || chunkSize > maxChunkSize {
		return archiveHeader{}, fmt.Errorf("chunk size %d out of bounds", chunkSize)
	}
	h := archiveHeader{version: archiveVersion, chunkSize: chunkSize, kdf: kdfHKDFSHA256}
	if spec.passphraseEnv != "" {
		h.kdf, h.kdfTime, h.kdfMemKB, h.kdfPar = kdfArgon2id, argonDefaultTime, argonDefaultMemKB, argonDefaultPar
	}
	if _, err := io.ReadFull(rand.Reader, h.salt[:]); err != nil {
		return archiveHeader{}, err
	}
	if _, err := io.ReadFull(rand.Reader, h.baseNonce[:]); err != nil {
		return archiveHeader{}, err
	}
	copy(h.raw[:8], archiveMagic)
	h.raw[8], h.raw[9] = h.version, h.kdf
	binary.BigEndian.PutUint32(h.raw[12:16], h.chunkSize)
	binary.BigEndian.PutUint32(h.raw[16:20], h.kdfTime)
	binary.BigEndian.PutUint32(h.raw[20:24], h.kdfMemKB)
	binary.BigEndian.PutUint32(h.raw[24:28], h.kdfPar)
	copy(h.raw[28:44], h.salt[:])
	copy(h.raw[44:56], h.baseNonce[:])
	return h, nil
}

func chunkNonceAndAAD(h archiveHeader, index uint64, flag byte) ([]byte, []byte) {
	nonce := h.baseNonce
	var ctr [8]byte
	binary.BigEndian.PutUint64(ctr[:], index)
	for i := range 8 {
		nonce[4+i] ^= ctr[i]
	}
	var aad [headerSize + 9]byte
	copy(aad[:headerSize], h.raw[:])
	binary.BigEndian.PutUint64(aad[headerSize:headerSize+8], index)
	aad[headerSize+8] = flag
	return nonce[:], aad[:]
}

func newGCM(dek []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func encryptStream(dst io.Writer, src io.Reader, spec keySpec, chunkSize uint32) (int64, error) {
	hdr, err := newEncryptHeader(spec, chunkSize)
	if err != nil {
		return 0, err
	}
	dek, err := deriveDEK(spec, hdr)
	if err != nil {
		return 0, err
	}
	defer clear(dek)
	aead, err := newGCM(dek)
	if err != nil {
		return 0, err
	}
	if _, err := dst.Write(hdr.raw[:]); err != nil {
		return 0, err
	}
	readChunk := func(buf []byte) (int, bool, error) {
		n, rErr := io.ReadFull(src, buf)
		if rErr == nil {
			return n, false, nil
		}
		if errors.Is(rErr, io.EOF) || errors.Is(rErr, io.ErrUnexpectedEOF) {
			return n, true, nil
		}
		return 0, false, rErr
	}
	cur, next := make([]byte, hdr.chunkSize), make([]byte, hdr.chunkSize)
	defer func() {
		clear(cur)
		clear(next)
	}()
	curN, eof, err := readChunk(cur)
	if err != nil {
		return 0, err
	}
	var total int64
	var index uint64
	var prefix [5]byte
	for {
		if index == math.MaxUint64 {
			return total, errors.New("archive exceeds maximum chunk count")
		}
		var nextN int
		var nextEOF bool
		final := eof
		if !eof {
			if nextN, nextEOF, err = readChunk(next); err != nil {
				return total, err
			}
			if nextN == 0 && nextEOF {
				final = true
			}
		}
		flag := byte(chunkFlagContinue)
		if final {
			flag = chunkFlagFinal
		}
		nonce, aad := chunkNonceAndAAD(hdr, index, flag)
		ct := aead.Seal(nil, nonce, cur[:curN], aad)
		prefix[0] = flag
		binary.BigEndian.PutUint32(prefix[1:5], uint32(len(ct)))
		if _, err := dst.Write(prefix[:]); err != nil {
			return total, err
		}
		if _, err := dst.Write(ct); err != nil {
			return total, err
		}
		total += int64(curN)
		if final {
			return total, nil
		}
		cur, next, curN, eof = next, cur, nextN, nextEOF
		index++
	}
}

func decryptStream(dst io.Writer, src io.Reader, spec keySpec) (int64, error) {
	var rawHdr [headerSize]byte
	if _, err := io.ReadFull(src, rawHdr[:]); err != nil {
		return 0, errors.New("failed to read PSDR0001 archive header")
	}
	hdr, err := decodeHeader(rawHdr[:])
	if err != nil {
		return 0, err
	}
	dek, err := deriveDEK(spec, hdr)
	if err != nil {
		return 0, err
	}
	defer clear(dek)
	aead, err := newGCM(dek)
	if err != nil {
		return 0, err
	}
	maxCT := hdr.chunkSize + gcmTagSize
	ctBuf := make([]byte, maxCT)
	var plainBuf []byte
	defer func() {
		clear(ctBuf)
		clear(plainBuf[:cap(plainBuf)])
	}()
	var prefix [5]byte
	var total int64
	for index := uint64(0); ; index++ {
		if _, err := io.ReadFull(src, prefix[:]); err != nil {
			return total, errors.New("archive is truncated before final authenticated chunk")
		}
		flag, ctLen := prefix[0], binary.BigEndian.Uint32(prefix[1:5])
		if (flag != chunkFlagContinue && flag != chunkFlagFinal) || ctLen < gcmTagSize || ctLen > maxCT ||
			(flag == chunkFlagContinue && ctLen == gcmTagSize) {
			return total, errors.New("invalid archive chunk framing")
		}
		if _, err := io.ReadFull(src, ctBuf[:ctLen]); err != nil {
			return total, errors.New("archive chunk ciphertext is truncated")
		}
		nonce, aad := chunkNonceAndAAD(hdr, index, flag)
		plain, err := aead.Open(plainBuf[:0], nonce, ctBuf[:ctLen], aad)
		if err != nil {
			return total, errors.New("archive decryption failed: authentication tag mismatch or wrong key")
		}
		plainBuf = plain
		if len(plain) > 0 {
			if _, err := dst.Write(plain); err != nil {
				return total, err
			}
			total += int64(len(plain))
		}
		if flag == chunkFlagFinal {
			var extra [1]byte
			if n, rErr := io.ReadFull(src, extra[:]); n > 0 || !errors.Is(rErr, io.EOF) {
				return total, errors.New("archive contains unexpected trailing data after final chunk")
			}
			return total, nil
		}
		if index == math.MaxUint64 {
			return total, errors.New("archive exceeds maximum chunk count")
		}
	}
}

func generateKeyFile(output string, force bool) (string, error) {
	if output == "" {
		return "", errors.New("--output is required")
	}
	parent := filepath.Dir(output)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	key, err := secretkey.Fresh()
	if err != nil {
		return "", err
	}
	defer clear(key)
	fp := secretkey.Fingerprint(key)
	if force {
		return fp, secretkey.WriteKeys(output, key)
	}
	f, err := os.CreateTemp(parent, ".persona-dr-key-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := errors.Join(f.Chmod(0o600), writeAll(f, key), f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if err := os.Link(tmp, output); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("key file %s already exists (pass --force to overwrite)", output)
		}
		return "", err
	}
	return fp, errors.Join(os.Remove(tmp), secretkey.SyncDir(parent))
}

func writeAll(w io.Writer, b []byte) error {
	_, err := w.Write(b)
	return err
}
