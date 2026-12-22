package openaispeech

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"unicode/utf8"
)

const (
	sttResponseLimit = 4 << 20
	glossaryMaxRunes = 600
)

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
	Text     string          `json:"text"`
	Duration float64         `json:"duration"`
	Segments []sttAPISegment `json:"segments"`
}

type sttAPISegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

func glossaryPrompt(terms []string) string {
	if len(terms) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(terms))
	var parts []string
	total := 0
	for _, raw := range terms {
		term := strings.TrimSpace(raw)
		if term == "" {
			continue
		}
		key := strings.ToLower(term)
		if _, dup := seen[key]; dup {
			continue
		}
		n := utf8.RuneCountInString(term)
		sep := 0
		if len(parts) > 0 {
			sep = 2 // ", "
		}
		if total+sep+n > glossaryMaxRunes {
			break
		}
		seen[key] = struct{}{}
		parts = append(parts, term)
		total += sep + n
	}
	return strings.Join(parts, ", ")
}

func transcribeWAV(ctx context.Context, client *http.Client, endpoint, key, model, langHint, prompt string, pcm []byte, chunkStart float64) (sttResult, error) {
	if client == nil {
		client = &http.Client{}
	}
	wav := encodeWAV(pcm)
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
	if err := mw.WriteField("model", model); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
	}
	if err := mw.WriteField("response_format", "verbose_json"); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
	}
	if langHint != "" {
		if err := mw.WriteField("language", langHint); err != nil {
			return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
		}
	}
	if prompt != "" {
		if err := mw.WriteField("prompt", prompt); err != nil {
			return sttResult{}, &failure{service: serviceASR, kind: failFailed, err: err}
		}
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

	chunkDur := samplesToSec(int64(len(pcm) / 2))
	return parseSTTResponse(raw, resp.Header.Get("Content-Type"), resp.StatusCode, chunkStart, chunkDur)
}

func isNonEmptyJSONError(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 &&
		!bytes.Equal(t, []byte("null")) &&
		!bytes.Equal(t, []byte("false")) &&
		!bytes.Equal(t, []byte(`""`)) &&
		!bytes.Equal(t, []byte("{}"))
}

func parseSTTResponse(raw []byte, contentType string, statusCode int, chunkStart, chunkDur float64) (sttResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return sttResult{duration: chunkDur}, nil
	}

	plainTextResult := func() sttResult {
		text := strings.TrimSpace(string(trimmed))
		out := sttResult{duration: chunkDur}
		if text != "" {
			out.sentences = []sttSentence{{start: chunkStart, end: chunkStart + chunkDur, text: text}}
		}
		return out
	}

	mediaType, _, _ := mime.ParseMediaType(contentType)
	if trimmed[0] != '{' && mediaType == "text/plain" {
		// Some minimal servers ignore verbose_json and return text/plain.
		return plainTextResult(), nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		if mediaType == "text/plain" {
			return plainTextResult(), nil
		}
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, status: statusCode, err: fmt.Errorf("decode transcription response: %w", err)}
	}
	if obj == nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, status: statusCode, msg: "unexpected null transcription response"}
	}
	if errRaw, hasErr := obj["error"]; hasErr && isNonEmptyJSONError(errRaw) {
		msg := readErrorMessage(bytes.NewReader(trimmed))
		if msg == "" {
			msg = cut(string(bytes.TrimSpace(errRaw)), 200)
		}
		return sttResult{}, &failure{
			service: serviceASR,
			kind:    classifyHTTP(statusCode, msg),
			status:  statusCode,
			msg:     msg,
		}
	}
	_, hasText := obj["text"]
	_, hasSegments := obj["segments"]
	if !hasText && !hasSegments {
		msg := readErrorMessage(bytes.NewReader(trimmed))
		if msg == "" {
			msg = "unexpected JSON response without transcription text"
		}
		return sttResult{}, &failure{
			service: serviceASR,
			kind:    classifyHTTP(statusCode, msg),
			status:  statusCode,
			msg:     msg,
		}
	}

	var parsed sttAPIResponse
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return sttResult{}, &failure{service: serviceASR, kind: failFailed, status: statusCode, err: fmt.Errorf("decode transcription response: %w", err)}
	}

	dur := parsed.Duration
	if dur <= 0 {
		dur = chunkDur
	}
	out := sttResult{duration: dur}
	for _, seg := range parsed.Segments {
		text := strings.TrimSpace(seg.Text)
		if text == "" {
			continue
		}
		s := clampFloat(seg.Start, 0, chunkDur)
		e := clampFloat(seg.End, s, chunkDur)
		if e == s && chunkDur > 0 && len(parsed.Segments) == 1 {
			e = chunkDur
		}
		out.sentences = append(out.sentences, sttSentence{
			start: chunkStart + s,
			end:   chunkStart + e,
			text:  text,
		})
	}
	if len(out.sentences) == 0 {
		if text := strings.TrimSpace(parsed.Text); text != "" {
			out.sentences = []sttSentence{{
				start: chunkStart,
				end:   chunkStart + chunkDur,
				text:  text,
			}}
		}
	}
	return out, nil
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
