package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
)

const (
	maxImageBytes = 3 << 20
	maxFileBytes  = 50 << 20
)

var errBlobTooLarge = errors.New("media blob too large")

// uploadImage uploads an image and returns the platform image key.
func (a *feishuAPI) uploadImage(ctx context.Context, name, mime, dataB64 string) (string, error) {
	data, err := decodeBlobBounded(dataB64, maxImageBytes)
	if err != nil {
		if errors.Is(err, errBlobTooLarge) {
			return "", &platformError{status: http.StatusBadRequest, msg: "image too large"}
		}
		return "", err
	}
	body, contentType, err := botcodec.ImageUpload(name, imageExtension(name, mime), data)
	if err != nil {
		return "", err
	}
	data2, err := a.postMultipart(ctx, "/open-apis/im/v1/images", body, contentType)
	if err != nil {
		return "", err
	}
	return keyFromUpload(data2, "image_key")
}

// uploadFile uploads a file and returns the platform file key.
func (a *feishuAPI) uploadFile(ctx context.Context, name, mime, dataB64 string) (string, error) {
	data, err := decodeBlobBounded(dataB64, maxFileBytes)
	if err != nil {
		if errors.Is(err, errBlobTooLarge) {
			return "", &platformError{status: http.StatusBadRequest, msg: "file too large"}
		}
		return "", err
	}
	body, contentType, err := fileUpload(name, data)
	if err != nil {
		return "", err
	}
	data2, err := a.postMultipart(ctx, "/open-apis/im/v1/files", body, contentType)
	if err != nil {
		return "", err
	}
	return keyFromUpload(data2, "file_key")
}

func decodeBlobBounded(b64 string, maxBytes int) ([]byte, error) {
	if maxBytes < 0 {
		return nil, errBlobTooLarge
	}
	maxEncoded := base64.StdEncoding.EncodedLen(maxBytes)
	var nonWS int
	var hasNonCRLFWhitespace bool
	var prev2, prev1 byte
	for i := 0; i < len(b64); i++ {
		c := b64[i]
		if c == '\r' || c == '\n' {
			continue
		}
		if c == ' ' || c == '\t' {
			hasNonCRLFWhitespace = true
			continue
		}
		nonWS++
		if nonWS > maxEncoded {
			return nil, errBlobTooLarge
		}
		prev2, prev1 = prev1, c
	}
	if nonWS == 0 && !hasNonCRLFWhitespace {
		return []byte{}, nil
	}
	est := 0
	if nonWS%4 == 0 {
		pad := 0
		if prev1 == '=' {
			pad = 1
			if prev2 == '=' {
				pad = 2
			}
		}
		est = (nonWS/4)*3 - pad
		if est > maxBytes {
			return nil, errBlobTooLarge
		}
	}
	dec := base64.NewDecoder(base64.StdEncoding, strings.NewReader(b64))
	var out bytes.Buffer
	if est > 0 && est <= maxBytes {
		out.Grow(est + 512)
	}
	if _, err := io.Copy(&out, io.LimitReader(dec, int64(maxBytes)+1)); err != nil {
		return nil, err
	}
	if out.Len() > maxBytes {
		return nil, errBlobTooLarge
	}
	return out.Bytes(), nil
}

// uploadBlob uploads one media segment. Uploads create no message, so any failure is definitely
// not-sent and retryable under the same segment.
func (a *feishuAPI) uploadBlob(ctx context.Context, pl plannedSegment) (string, error) {
	if pl.blob == nil {
		return "", fmt.Errorf("%w: missing media blob", errDefiniteNotSent)
	}
	var (
		key string
		err error
	)
	if pl.kind == "image" {
		key, err = a.uploadImage(ctx, pl.blob.Name, pl.blob.Mime, pl.blob.Data)
	} else {
		key, err = a.uploadFile(ctx, pl.blob.Name, pl.blob.Mime, pl.blob.Data)
	}
	if err != nil {
		return "", fmt.Errorf("%w: upload %s: %v", errDefiniteNotSent, pl.kind, err)
	}
	return key, nil
}

func imageExtension(name, mime string) string {
	m := strings.ToLower(strings.TrimSpace(mime))
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = strings.TrimSpace(m[:i])
	}
	switch m {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	}
	if ext := strings.ToLower(path.Ext(name)); ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" {
		return ext
	}
	return ".jpg"
}

func safeUploadFileName(raw string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if cleaned == "" {
		return "file"
	}
	base := path.Base(cleaned)
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, base)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return "file"
	}
	return base
}

// fileUpload builds the multipart body with the file metadata fields first in deterministic order.
func fileUpload(name string, data []byte) ([]byte, string, error) {
	safeName := safeUploadFileName(name)
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fields := []struct {
		key   string
		value string
	}{
		{key: "file_type", value: "stream"},
		{key: "file_name", value: safeName},
	}
	for _, f := range fields {
		if err := w.WriteField(f.key, f.value); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreateFormFile("file", safeName)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

func (a *feishuAPI) postMultipart(ctx context.Context, p string, body []byte, contentType string) (json.RawMessage, error) {
	token, err := a.token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.domain, "/")+p, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &platformError{status: resp.StatusCode, transport: true, msg: "invalid upload response"}
	}
	if resp.StatusCode/100 != 2 || env.Code != 0 {
		return nil, &platformError{status: resp.StatusCode, code: env.Code, msg: clip(env.Msg, 200)}
	}
	return env.Data, nil
}

func keyFromUpload(data json.RawMessage, field string) (string, error) {
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		return "", &platformError{transport: true, msg: "invalid upload data"}
	}
	key := out[field]
	if key == "" {
		return "", &platformError{status: 200, transport: true, msg: "missing upload key"}
	}
	return key, nil
}
