package kb

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	attachmentPoolDir      = "attachments"
	attachmentByHashDir    = "by-hash"
	attachmentByHashPrefix = "attachments/by-hash/"
	attachmentTmpDir       = ".tmp"
)

// isPoolAttachmentRef reports whether rel points into the shared content-addressed attachment pool.
func isPoolAttachmentRef(rel string) bool {
	return strings.HasPrefix(filepath.ToSlash(filepath.Clean(rel)), attachmentByHashPrefix)
}

// AttachmentPath resolves a markdown attachment link from a chat's message day file to an absolute path under the
// store directory. It supports both content-addressed pool links ("attachments/by-hash/<xx>/<sha256><ext>") and
// legacy chat-local links ("attachments/<day>/..."), rejecting any path traversal outside the store.
func (s *Store) AttachmentPath(chatID, rel string) (string, bool) {
	if s == nil || rel == "" {
		return "", false
	}
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	if strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", false
	}
	if strings.HasPrefix(clean, attachmentByHashPrefix) {
		poolRoot := filepath.Join(s.Dir, attachmentPoolDir, attachmentByHashDir)
		full := filepath.Join(s.Dir, filepath.FromSlash(clean))
		if !pathWithinDir(full, poolRoot) {
			return "", false
		}
		return full, true
	}
	if strings.HasPrefix(clean, "attachments/") && SafeID(chatID) != "" {
		chatAttRoot := s.path(KindChat, chatID, "attachments")
		full := filepath.Join(s.path(KindChat, chatID), filepath.FromSlash(clean))
		if !pathWithinDir(full, chatAttRoot) {
			return "", false
		}
		return full, true
	}
	return "", false
}

func pathWithinDir(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	return rel != "" && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

// attachmentTempFile allocates a private temporary path under <dir>/attachments/.tmp/ for staging an attachment
// download before hashing and content-addressed placement.
func (s *Store) attachmentTempFile() (string, error) {
	tmpDir := filepath.Join(s.Dir, attachmentPoolDir, attachmentTmpDir)
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(tmpDir, "dl-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// storeAttachmentFromTemp computes the SHA-256 digest and extension of the downloaded file at tmp and places it once
// in attachments/by-hash/<sha256[:2]>/<sha256><ext>. If a blob with the same SHA-256 already exists, tmp is removed
// and the existing blob path is returned so duplicate media is never written twice.
func (s *Store) storeAttachmentFromTemp(tmp, media, typ string) (string, error) {
	f, err := os.Open(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	var header [512]byte
	n, readErr := io.ReadFull(f, header[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		_ = f.Close()
		return "", readErr
	}
	if n > 0 {
		_, _ = h.Write(header[:n])
	}
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}

	digest := hex.EncodeToString(h.Sum(nil))
	shard := digest[:2]
	ext := attachmentExt(media, typ, header[:n])
	shardDir := filepath.Join(s.Dir, attachmentPoolDir, attachmentByHashDir, shard)

	// Check for an existing blob with the same SHA-256 digest (exact name or any extension variant) so identical
	// content always occupies a single physical file.
	if existing, ok := findExistingPoolBlob(shardDir, digest, ext); ok {
		_ = os.Remove(tmp)
		return attachmentByHashPrefix + shard + "/" + existing, nil
	}

	if err := os.MkdirAll(shardDir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return "", err
	}
	base := digest + ext
	dst := filepath.Join(shardDir, base)
	if err := os.Rename(tmp, dst); err != nil {
		if existing, ok := findExistingPoolBlob(shardDir, digest, ext); ok {
			_ = os.Remove(tmp)
			return attachmentByHashPrefix + shard + "/" + existing, nil
		}
		return "", err
	}
	return attachmentByHashPrefix + shard + "/" + base, nil
}

func findExistingPoolBlob(shardDir, digest, ext string) (string, bool) {
	if info, err := os.Stat(filepath.Join(shardDir, digest+ext)); err == nil && info.Mode().IsRegular() {
		return digest + ext, true
	}
	entries, err := os.ReadDir(shardDir)
	if err != nil {
		return "", false
	}
	prefix := digest + "."
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == digest || strings.HasPrefix(name, prefix) {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				return name, true
			}
		}
	}
	return "", false
}

// attachmentExt chooses a safe lowercase file extension from the media reference, falling back to magic-byte MIME
// sniffing, and finally to the legacy IMAGE/POST ".jpg" fallback.
func attachmentExt(media, typ string, header []byte) string {
	if ext := extFromMedia(media); ext != "" {
		return ext
	}
	if ext := sniffAttachmentExt(header); ext != "" {
		return ext
	}
	if typ == "IMAGE" || typ == "POST" {
		return ".jpg"
	}
	return ""
}

func extFromMedia(media string) string {
	raw := filepath.Ext(strings.SplitN(media, "?", 2)[0])
	if raw == "" || len(raw) > 6 || raw[0] != '.' {
		return ""
	}
	ext := strings.ToLower(raw)
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return ""
		}
	}
	if ext == ".jpeg" {
		return ".jpg"
	}
	return ext
}

// sniffAttachmentExt detects a file extension from leading magic bytes when the media reference carries no extension.
func sniffAttachmentExt(header []byte) string {
	if len(header) == 0 {
		return ""
	}
	switch {
	case len(header) >= 3 && header[0] == 0xff && header[1] == 0xd8 && header[2] == 0xff:
		return ".jpg"
	case len(header) >= 8 && bytes.Equal(header[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return ".png"
	case len(header) >= 6 && (bytes.HasPrefix(header, []byte("GIF87a")) || bytes.HasPrefix(header, []byte("GIF89a"))):
		return ".gif"
	case len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP")):
		return ".webp"
	case len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WAVE")):
		return ".wav"
	case len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("AVI ")):
		return ".avi"
	case len(header) >= 12 && bytes.Equal(header[4:8], []byte("ftyp")):
		brand := string(header[8:12])
		switch brand {
		case "heic", "heix", "hevc", "hevx", "mif1", "msf1":
			return ".heic"
		case "qt  ":
			return ".mov"
		case "M4A ", "M4B ":
			return ".m4a"
		default:
			return ".mp4"
		}
	case bytes.HasPrefix(header, []byte("%PDF-")):
		return ".pdf"
	case len(header) >= 4 && (bytes.Equal(header[:4], []byte("PK\x03\x04")) || bytes.Equal(header[:4], []byte("PK\x05\x06")) || bytes.Equal(header[:4], []byte("PK\x07\x08"))):
		return ".zip"
	case len(header) >= 2 && header[0] == 0x1f && header[1] == 0x8b:
		return ".gz"
	case bytes.HasPrefix(header, []byte("OggS")):
		return ".ogg"
	case len(header) >= 4 && bytes.Equal(header[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}):
		return ".webm"
	case bytes.HasPrefix(header, []byte("ID3")) || (len(header) >= 2 && header[0] == 0xff && (header[1] == 0xfb || header[1] == 0xf3 || header[1] == 0xf2)):
		return ".mp3"
	case bytes.HasPrefix(header, []byte("#!AMR")):
		return ".amr"
	case bytes.HasPrefix(header, []byte("#!SILK")) || bytes.HasPrefix(header, []byte("\x02#!SILK")):
		return ".silk"
	case bytes.HasPrefix(header, []byte("fLaC")):
		return ".flac"
	}
	mime := strings.SplitN(http.DetectContentType(header), ";", 2)[0]
	switch mime {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	case "image/x-icon":
		return ".ico"
	case "application/pdf":
		return ".pdf"
	case "application/zip":
		return ".zip"
	case "application/x-gzip":
		return ".gz"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "audio/mpeg":
		return ".mp3"
	case "audio/ogg":
		return ".ogg"
	case "audio/wave":
		return ".wav"
	}
	return ""
}

// collectPoolRefs extracts every content-addressed attachment pool reference from markdown text into live.
func collectPoolRefs(text string, live map[string]bool) {
	for _, ref := range attachmentRef.FindAllStringSubmatch(text, -1) {
		rel := filepath.ToSlash(filepath.Clean(ref[1]))
		if strings.HasPrefix(rel, attachmentByHashPrefix) {
			live[rel] = true
		}
	}
}

// sweepAttachmentPoolLocked deletes any blob in attachments/by-hash/ that is not in live and removes empty shard
// directories (as well as abandoned download temp files older than an hour). Callers hold chatMu and archive locks.
func (s *Store) sweepAttachmentPoolLocked(live map[string]bool) (removed int) {
	poolDir := filepath.Join(s.Dir, attachmentPoolDir, attachmentByHashDir)
	shards, err := os.ReadDir(poolDir)
	if err == nil {
		for _, shard := range shards {
			if !shard.IsDir() {
				continue
			}
			shardPath := filepath.Join(poolDir, shard.Name())
			files, err := os.ReadDir(shardPath)
			if err != nil {
				continue
			}
			for _, f := range files {
				if f.IsDir() {
					continue
				}
				rel := attachmentByHashPrefix + shard.Name() + "/" + f.Name()
				if !live[rel] {
					if os.Remove(filepath.Join(shardPath, f.Name())) == nil {
						removed++
					}
				}
			}
			removeEmptyDirs(shardPath)
		}
	}
	s.sweepStaleAttachmentTemps()
	return removed
}

func (s *Store) sweepStaleAttachmentTemps() {
	tmpDir := filepath.Join(s.Dir, attachmentPoolDir, attachmentTmpDir)
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return
	}
	staleBefore := time.Now().Add(-time.Hour)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(staleBefore) {
			_ = os.Remove(filepath.Join(tmpDir, e.Name()))
		}
	}
	removeEmptyDirs(tmpDir)
}

// sweepAttachmentPoolFromAllChatsLocked collects pool references across all remaining chats and removes unreferenced
// blobs (used after ForgetSource deletes chats). Any non-ErrNotExist error listing chats/days or reading a day file
// fails closed and skips pool blob deletion. Callers hold chatMu and metaMu.
func (s *Store) sweepAttachmentPoolFromAllChatsLocked() int {
	poolDir := filepath.Join(s.Dir, attachmentPoolDir, attachmentByHashDir)
	if _, err := os.Stat(poolDir); errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	chatIDs, err := s.entityIDs(KindChat)
	if err != nil {
		s.sweepStaleAttachmentTemps()
		return 0
	}
	live := map[string]bool{}
	for _, id := range chatIDs {
		days, err := s.messageDays(id)
		if err != nil {
			s.sweepStaleAttachmentTemps()
			return 0
		}
		for _, d := range days {
			raw, err := os.ReadFile(s.path(KindChat, id, "messages", d+".md"))
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					s.sweepStaleAttachmentTemps()
					return 0
				}
				continue
			}
			collectPoolRefs(string(raw), live)
		}
	}
	return s.sweepAttachmentPoolLocked(live)
}
