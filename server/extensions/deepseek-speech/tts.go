package deepseekspeech

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode"
)

type ttsRequestBody struct {
	Text    string `json:"text"`
	VoiceID string `json:"voice_id"`
	Format  string `json:"format"`
}

// billingChars is DeepSeek's billed length: each Han character counts as two,
// every other character as one. One request takes at most 10000.
func billingChars(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// synthesize calls POST <endpoint> requesting 24 kHz mono PCM16LE and streams
// audio chunks to onPCM as they arrive.
func synthesize(ctx context.Context, client *http.Client, endpoint, key, voice, text string, onPCM func(rate int, pcm []byte) error) error {
	if client == nil {
		client = &http.Client{}
	}
	if n := billingChars(text); n > maxTTSBillingChars {
		return &failure{service: serviceTTS, kind: failFailed, msg: fmt.Sprintf("text is %d billing characters, over the %d limit", n, maxTTSBillingChars)}
	}
	payload, err := json.Marshal(ttsRequestBody{Text: text, VoiceID: voice, Format: "pcm"})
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
	if err := checkTTSContentType(resp); err != nil {
		return err
	}

	var carry byte
	hasCarry := false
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
		return onPCM(ttsSampleRate, chunk)
	}

	buf := make([]byte, 8192)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if err := emit(buf[:n]); err != nil {
				return err
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return &failure{service: serviceTTS, kind: failNetwork, err: readErr}
		}
	}
}

// checkTTSContentType rejects HTTP 200 responses whose Content-Type cannot be
// raw PCM audio (such as JSON error envelopes, proxy HTML pages, or compressed
// audio streams) so they are never forwarded to speakers as static or accepted
// as a healthy probe.
func checkTTSContentType(resp *http.Response) error {
	raw := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if raw == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return &failure{
			service: serviceTTS,
			kind:    failFailed,
			status:  resp.StatusCode,
			msg:     fmt.Sprintf("unexpected content-type %q", raw),
		}
	}
	switch mediaType {
	case "audio/pcm", "audio/l16", "audio/raw", "application/octet-stream", "binary/octet-stream":
		return nil
	}
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		mediaType == "application/xml" || strings.HasSuffix(mediaType, "+xml") ||
		strings.HasPrefix(mediaType, "text/") {
		msg := readErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("unexpected %s response", mediaType)
		}
		return &failure{
			service: serviceTTS,
			kind:    classifyHTTP(resp.StatusCode, msg),
			status:  resp.StatusCode,
			msg:     msg,
		}
	}
	return &failure{
		service: serviceTTS,
		kind:    failFailed,
		status:  resp.StatusCode,
		msg:     fmt.Sprintf("unexpected audio content-type %q", mediaType),
	}
}
