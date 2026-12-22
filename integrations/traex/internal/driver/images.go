package driver

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// ensureImageDirLocked creates the private directory that holds inbound image
// bytes for the app-server's localImage input blocks. It is 0700 and removed
// on Close. The directory lives under the OS temp root so image bytes never
// land in the scanned TRAE home tree. Callers must hold d.imageDirMu.
func (d *Driver) ensureImageDirLocked() (string, error) {
	if d.imageDirClosed {
		return "", errors.New("driver closed")
	}
	if d.imageDir != "" {
		return d.imageDir, nil
	}
	dir, err := os.MkdirTemp("", "traex-images-*")
	if err != nil {
		return "", fmt.Errorf("create image dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("chmod image dir: %w", err)
	}
	d.imageDir = dir
	return dir, nil
}

// materializeImages decodes inbound base64 images into private 0600 files and
// returns app-server localImage input blocks. Both raw base64 and data URLs
// are accepted. The returned paths are valid for the lifetime of the driver.
func (d *Driver) materializeImages(images []runtimesdk.SendImage) ([]appserver.InputItem, error) {
	if len(images) == 0 {
		return nil, nil
	}
	type decodedImage struct {
		raw  []byte
		name string
	}
	decoded := make([]decodedImage, 0, len(images))
	for i, img := range images {
		raw, mime, err := decodeImageData(img)
		if err != nil {
			return nil, fmt.Errorf("image %d: %w", i, err)
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("image %d: empty data", i)
		}
		name, err := randomImageName(mime, img.Name)
		if err != nil {
			return nil, err
		}
		decoded = append(decoded, decodedImage{raw: raw, name: name})
	}

	d.imageDirMu.Lock()
	defer d.imageDirMu.Unlock()

	dir, err := d.ensureImageDirLocked()
	if err != nil {
		return nil, err
	}
	out := make([]appserver.InputItem, 0, len(decoded))
	for i, img := range decoded {
		path := filepath.Join(dir, img.name)
		if err := os.WriteFile(path, img.raw, 0o600); err != nil {
			return nil, fmt.Errorf("write image %d: %w", i, err)
		}
		out = append(out, appserver.LocalImageInput(path))
	}
	return out, nil
}

// decodeImageData extracts the raw bytes and effective mime from a SendImage.
func decodeImageData(img runtimesdk.SendImage) ([]byte, string, error) {
	data := strings.TrimSpace(img.Data)
	mime := strings.TrimSpace(img.Mime)
	if idx := strings.Index(data, "base64,"); strings.HasPrefix(data, "data:") && idx >= 0 {
		if mime == "" {
			head := data[5:idx]
			if semi := strings.Index(head, ";"); semi >= 0 {
				head = head[:semi]
			}
			mime = head
		}
		data = data[idx+len("base64,"):]
	}
	data = strings.TrimSpace(data)
	if data == "" {
		return nil, mime, nil
	}
	// StdEncoding is the common wire form; tolerate unpadded/URL-safe variants.
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(data)
		if err != nil {
			raw, err = base64.URLEncoding.DecodeString(data)
			if err != nil {
				return nil, "", fmt.Errorf("invalid base64 image data: %w", err)
			}
		}
	}
	return raw, mime, nil
}

// imageExt maps a mime type (or a client-supplied file name) to a safe extension.
func imageExt(mime, name string) string {
	if ext := strings.ToLower(filepath.Ext(name)); len(ext) >= 2 && len(ext) <= 6 {
		switch ext {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tiff", ".heic":
			return ext
		}
	}
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	case "image/tiff":
		return ".tiff"
	case "image/heic", "image/heif":
		return ".heic"
	default:
		return ".png"
	}
}

func randomImageName(mime, name string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("image id: %w", err)
	}
	return hex.EncodeToString(b[:]) + imageExt(mime, name), nil
}

// buildTurnInput composes the text block and image blocks for a turn. Text is
// emitted first when present so pure-image turns still carry the image blocks.
func buildTurnInput(text string, images []appserver.InputItem) []appserver.InputItem {
	input := make([]appserver.InputItem, 0, len(images)+1)
	if strings.TrimSpace(text) != "" {
		input = append(input, appserver.TextInput(text))
	}
	input = append(input, images...)
	return input
}
