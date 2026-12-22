package store

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"time"
)

const fileFingerprintRacyWindow = 2 * time.Second

// fpNow returns the wall clock used for racy-clean window evaluation (overridable in unit tests).
var fpNow = time.Now

// FileFingerprint captures both filesystem stat metadata (existence, size, nanosecond
// mtime/ctime, Unix dev/ino when available, and capture-time racy-window status) and the
// SHA-256 digest of a file's bytes. Recording Racy at capture time prevents the classic
// racy-clean miss where an in-place same-tick overwrite is only checked after >2s have elapsed.
type FileFingerprint struct {
	Exists    bool
	Racy      bool
	Size      int64
	ModNano   int64
	CtimeNano int64
	Dev       uint64
	Ino       uint64
	SHA256    [32]byte
}

// StatIdentity returns the platform device and inode identity for fi (0, 0 on platforms
// without Unix Stat_t), allowing atomic-rename writers to verify post-rename inode identity.
func StatIdentity(fi os.FileInfo) (dev, ino uint64) {
	dev, ino, _ = statPlatformMeta(fi)
	return dev, ino
}

func isRacyFingerprint(obs time.Time, fi os.FileInfo, dev, ino uint64, ctimeNano int64) bool {
	return (dev == 0 && ino == 0) ||
		obs.Sub(fi.ModTime()) < fileFingerprintRacyWindow ||
		(ctimeNano != 0 && obs.UnixNano()-ctimeNano < int64(fileFingerprintRacyWindow))
}

// ReadFileWithFingerprint opens path once, stats and reads from the same file descriptor
// (so metadata and bytes always match even across concurrent atomic renames), and returns
// its contents and FileFingerprint. A missing file returns (nil, FileFingerprint{Exists: false}, nil).
func ReadFileWithFingerprint(path string) ([]byte, FileFingerprint, error) {
	if path == "" {
		return nil, FileFingerprint{}, nil
	}
	obs := fpNow()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, FileFingerprint{Exists: false}, nil
	}
	if err != nil {
		return nil, FileFingerprint{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, FileFingerprint{}, err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, FileFingerprint{}, err
	}
	dev, ino, ctimeNano := statPlatformMeta(fi)
	fp := FileFingerprint{
		Exists:    true,
		Racy:      isRacyFingerprint(obs, fi, dev, ino, ctimeNano),
		Size:      int64(len(raw)),
		ModNano:   fi.ModTime().UnixNano(),
		CtimeNano: ctimeNano,
		Dev:       dev,
		Ino:       ino,
		SHA256:    sha256.Sum256(raw),
	}
	return raw, fp, nil
}

// StatFingerprintWithHash builds a FileFingerprint for path right after this process wrote
// content to disk. If stat fails or observes a different size, it returns a zero FileFingerprint
// (Exists == false) so callers treat the cached fingerprint as unknown and re-verify on next check.
func StatFingerprintWithHash(path string, content []byte) FileFingerprint {
	return StatFingerprintWithHashAndIdentity(path, content, 0, 0)
}

// StatFingerprintWithHashAndIdentity builds a FileFingerprint for path after an atomic write
// and verifies that the post-rename stat still matches the written temporary file's (dev, ino)
// when available. On any mismatch, size difference, or stat error it returns a zero FileFingerprint
// so callers treat the cached fingerprint as unknown and re-verify from disk on next check.
func StatFingerprintWithHashAndIdentity(path string, content []byte, expectDev, expectIno uint64) FileFingerprint {
	if path == "" {
		return FileFingerprint{}
	}
	obs := fpNow()
	fi, err := os.Stat(path)
	if err != nil || fi.Size() != int64(len(content)) {
		return FileFingerprint{}
	}
	dev, ino, ctimeNano := statPlatformMeta(fi)
	if (expectDev != 0 || expectIno != 0) && (dev != expectDev || ino != expectIno) {
		return FileFingerprint{}
	}
	return FileFingerprint{
		Exists:    true,
		Racy:      isRacyFingerprint(obs, fi, dev, ino, ctimeNano),
		Size:      int64(len(content)),
		ModNano:   fi.ModTime().UnixNano(),
		CtimeNano: ctimeNano,
		Dev:       dev,
		Ino:       ino,
		SHA256:    sha256.Sum256(content),
	}
}

// CheckFileChanged checks whether path changed relative to prev.
// When unchanged, changed is false, raw is nil, and next carries any refreshed stat metadata
// (including clearing Racy once the file ages safely past the racy-clean window) so callers
// retain their existing immutable in-memory pointer with zero JSON decoding. When changed is true,
// raw contains the new file bytes (or nil when the file was deleted) and next is the new FileFingerprint.
func CheckFileChanged(path string, prev FileFingerprint) (changed bool, raw []byte, next FileFingerprint, err error) {
	if path == "" {
		return false, nil, prev, nil
	}
	fi, serr := os.Stat(path)
	if errors.Is(serr, os.ErrNotExist) {
		if !prev.Exists {
			return false, nil, prev, nil
		}
		return true, nil, FileFingerprint{Exists: false}, nil
	}
	if serr != nil {
		return false, nil, prev, serr
	}

	dev, ino, ctimeNano := statPlatformMeta(fi)
	modNano := fi.ModTime().UnixNano()
	size := fi.Size()
	statMatches := prev.Exists &&
		size == prev.Size &&
		modNano == prev.ModNano &&
		ctimeNano == prev.CtimeNano &&
		dev == prev.Dev &&
		ino == prev.Ino

	now := fpNow()
	racyClean := prev.Racy || isRacyFingerprint(now, fi, dev, ino, ctimeNano)

	if statMatches && !racyClean {
		return false, nil, prev, nil
	}

	raw, cur, rerr := ReadFileWithFingerprint(path)
	if rerr != nil {
		return false, nil, prev, rerr
	}
	if !cur.Exists {
		if !prev.Exists {
			return false, nil, prev, nil
		}
		return true, nil, cur, nil
	}
	if prev.Exists && cur.SHA256 == prev.SHA256 {
		return false, nil, cur, nil
	}
	return true, raw, cur, nil
}
