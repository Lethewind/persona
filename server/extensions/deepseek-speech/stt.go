package deepseekspeech

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
)

const sttResponseLimit = 4 << 20

type sttSentence struct {
	start float64
	end   float64
	text  string
}

type sttResult struct {
	sentences []sttSentence
	duration  float64
}

type sttAPIResponse struct {
	RequestID  string  `json:"request_id"`
	Text       string  `json:"text"`
	DurationMS float64 `json:"duration_ms"`
}

// transcribeWAV posts one mono 16 kHz PCM16 WAV chunk to DeepSeek's ASR
// endpoint as multipart file `audio.wav` and maps its plain text answer onto
// the chunk's recording window.
func transcribeWAV(ctx context.Context, client *http.Client, endpoint, key string, pcm []byte, chunkStart float64) (sttResult, error) {
	if client == nil {
		client = &http.Client{}
	}
	chunkDur := samplesToSec(int64(len(pcm) / 2))
	if chunkDur > maxASRSeconds {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, msg: fmt.Sprintf("audio exceeds %d seconds", maxASRSeconds)}
	}
	wav := encodeWAV(pcm)
	if len(wav) > maxASRBytes {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, msg: "audio exceeds 8 MiB"}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="file"; filename="audio.wav"`)
	h.Set("Content-Type", "audio/wav")
	fw, err := mw.CreatePart(h)
	if err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
	}
	if _, err := fw.Write(wav); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
	}
	if err := mw.Close(); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failInvalidURL, err: err}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := client.Do(req)
	if err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failNetwork, err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := readErrorMessage(resp.Body)
		return sttResult{}, &failure{
			service: serviceASR,
			kind:    classifyHTTP(resp.StatusCode, msg),
			status:  resp.StatusCode,
			msg:     msg,
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, sttResponseLimit+1))
	if err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failNetwork, err: err}
	}
	if len(raw) > sttResponseLimit {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, msg: "transcription response exceeded 4 MiB"}
	}
	return parseSTTResponse(raw, resp.StatusCode, chunkStart, chunkDur)
}

func isNonEmptyJSONError(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 &&
		!bytes.Equal(t, []byte("null")) &&
		!bytes.Equal(t, []byte("false")) &&
		!bytes.Equal(t, []byte(`""`)) &&
		!bytes.Equal(t, []byte("{}"))
}

func parseHTTPCode(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil && n >= 400 && n <= 599 {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 400 && n <= 599 {
			return n
		}
	}
	return 0
}

func errorBodyStatus(obj map[string]json.RawMessage, fallback int) int {
	if errRaw, ok := obj["error"]; ok {
		var nested struct {
			Code   json.RawMessage `json:"code"`
			Status json.RawMessage `json:"status"`
		}
		if json.Unmarshal(errRaw, &nested) == nil {
			if code := parseHTTPCode(nested.Code); code != 0 {
				return code
			}
			if code := parseHTTPCode(nested.Status); code != 0 {
				return code
			}
		}
	}
	for _, field := range []string{"code", "status"} {
		if code := parseHTTPCode(obj[field]); code != 0 {
			return code
		}
	}
	return fallback
}

func parseSTTResponse(raw []byte, statusCode int, chunkStart, chunkDur float64) (sttResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return sttResult{duration: chunkDur}, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, status: statusCode, err: fmt.Errorf("decode transcription response: %w", err)}
	}
	if obj == nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, status: statusCode, msg: "unexpected null transcription response"}
	}
	if errRaw, hasErr := obj["error"]; hasErr && isNonEmptyJSONError(errRaw) {
		effStatus := errorBodyStatus(obj, statusCode)
		msg := readErrorMessage(bytes.NewReader(trimmed))
		if msg == "" {
			msg = cut(string(bytes.TrimSpace(errRaw)), 200)
		}
		return sttResult{}, &failure{
			service: serviceASR,
			kind:    classifyHTTP(effStatus, msg),
			status:  effStatus,
			msg:     msg,
		}
	}
	if _, hasText := obj["text"]; !hasText {
		effStatus := errorBodyStatus(obj, statusCode)
		msg := readErrorMessage(bytes.NewReader(trimmed))
		if msg == "" {
			msg = "unexpected JSON response without transcription text"
		}
		return sttResult{}, &failure{
			service: serviceASR,
			kind:    classifyHTTP(effStatus, msg),
			status:  effStatus,
			msg:     msg,
		}
	}
	var parsed sttAPIResponse
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, status: statusCode, err: fmt.Errorf("decode transcription response: %w", err)}
	}
	dur := chunkDur
	if parsed.DurationMS > 0 {
		dur = parsed.DurationMS / 1000
	}
	out := sttResult{duration: dur}
	if text := strings.TrimSpace(parsed.Text); text != "" {
		out.sentences = []sttSentence{{start: chunkStart, end: chunkStart + chunkDur, text: text}}
	}
	return out, nil
}
