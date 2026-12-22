package openaispeech

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
)

type ttsRequestBody struct {
	Model          string   `json:"model"`
	Input          string   `json:"input"`
	Voice          string   `json:"voice"`
	ResponseFormat string   `json:"response_format"`
	Speed          *float64 `json:"speed,omitempty"`
}

// synthesize calls POST <endpoint> requesting raw mono PCM16LE and streams audio chunks
// to onPCM as they arrive. If an OpenAI-compatible server returns a RIFF/WAVE header
// despite response_format="pcm", the WAV header is stripped transparently and its rate
// is forwarded.
func synthesize(ctx context.Context, client *http.Client, endpoint, key, model, voice, text string, speed *float64, defaultRate int, onPCM func(rate int, pcm []byte) error) error {
	if client == nil {
		client = &http.Client{}
	}
	payload, err := json.Marshal(ttsRequestBody{
		Model:          model,
		Input:          text,
		Voice:          voice,
		ResponseFormat: "pcm",
		Speed:          speed,
	})
	if err != nil {
		return &failure{service: serviceTTS, kind: failFailed, err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return &failure{service: serviceTTS, kind: failInvalidURL, err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := client.Do(req)
	if err != nil {
		return &failure{service: serviceTTS, kind: failNetwork, err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := readErrorMessage(resp.Body)
		return &failure{
			service: serviceTTS,
			kind:    classifyHTTP(resp.StatusCode, msg),
			status:  resp.StatusCode,
			msg:     msg,
		}
	}
	expectWAV, err := checkTTSContentType(resp)
	if err != nil {
		return err
	}

	rate := defaultRate
	headerChecked := false
	var head []byte
	var carry byte
	hasCarry := false

	resolveHeader := func(data []byte) ([]byte, error) {
		off, wavRate, status := inspectWAVHeader(data)
		switch status {
		case wavHeaderReady:
			if wavRate >= minTTSSampleRate && wavRate <= maxTTSSampleRate {
				rate = wavRate
			}
			return data[off:], nil
		case wavHeaderUnsupported:
			return nil, &failure{
				service: serviceTTS,
				kind:    failFailed,
				status:  resp.StatusCode,
				msg:     "unsupported WAV audio format (expected mono 16-bit PCM)",
			}
		default:
			if expectWAV {
				return nil, &failure{
					service: serviceTTS,
					kind:    failFailed,
					status:  resp.StatusCode,
					msg:     "invalid WAV response (expected mono 16-bit PCM)",
				}
			}
			return data, nil
		}
	}

	emit := func(chunk []byte) error {
		if len(chunk) == 0 {
			return nil
		}
		if hasCarry {
			merged := make([]byte, 1+len(chunk))
			merged[0] = carry
			copy(merged[1:], chunk)
			chunk = merged
			hasCarry = false
		}
		if len(chunk)%2 == 1 {
			carry = chunk[len(chunk)-1]
			hasCarry = true
			chunk = chunk[:len(chunk)-1]
		}
		if len(chunk) == 0 {
			return nil
		}
		return onPCM(rate, chunk)
	}

	buf := make([]byte, 8192)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			part := buf[:n]
			if !headerChecked {
				head = append(head, part...)
				_, _, status := inspectWAVHeader(head)
				if status == wavHeaderNeedMore && len(head) < maxWAVHeaderBytes {
					if readErr == nil {
						continue
					}
					if readErr != io.EOF {
						return &failure{service: serviceTTS, kind: failNetwork, err: readErr}
					}
				}
				headerChecked = true
				resolved, err := resolveHeader(head)
				head = nil
				if err != nil {
					return err
				}
				part = resolved
			}
			if err := emit(part); err != nil {
				return err
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				if !headerChecked && len(head) > 0 {
					part, err := resolveHeader(head)
					head = nil
					if err != nil {
						return err
					}
					if err := emit(part); err != nil {
						return err
					}
				}
				return nil
			}
			return &failure{service: serviceTTS, kind: failNetwork, err: readErr}
		}
	}
}

func checkTTSContentType(resp *http.Response) (bool, error) {
	raw := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if raw == "" {
		return false, nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	}
	switch mediaType {
	case "", "audio/pcm", "audio/l16", "audio/raw",
		"application/octet-stream", "binary/octet-stream":
		return false, nil
	case "audio/wav", "audio/x-wav", "audio/wave", "audio/vnd.wave":
		return true, nil
	}
	if strings.HasPrefix(mediaType, "text/") ||
		mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		mediaType == "application/xml" || strings.HasSuffix(mediaType, "+xml") {
		msg := readErrorMessage(resp.Body)
		kind := classifyHTTP(resp.StatusCode, msg)
		if msg == "" {
			msg = fmt.Sprintf("unexpected content-type %q", mediaType)
		}
		return false, &failure{service: serviceTTS, kind: kind, status: resp.StatusCode, msg: msg}
	}
	return false, &failure{
		service: serviceTTS,
		kind:    failFailed,
		status:  resp.StatusCode,
		msg:     fmt.Sprintf("unsupported audio content-type %q (expected PCM or WAV)", mediaType),
	}
}
