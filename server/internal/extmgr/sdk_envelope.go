package extmgr

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// The apps' Sentry SDKs (docs/protocol/protocol.md "Sentry SDK envelopes"): while the operator has configured a
// Sentry-compatible backend (telemetry.EnvelopesOn), the feature telemetry_sdk tells the apps (the web app, the iPhone
// app) to send, and an SDK posts each envelope here instead of to the backend, which an app cannot reach and whose key
// it never has. The manager forwards it (telemetry.ForwardEnvelope) from the user's own full devices only, within a
// size and a rate.
const (
	telemetrySDKFeature  = "telemetry_sdk"
	sdkEnvelopesPerMin   = 120      // envelopes one device sends in a minute
	sdkEnvelopeBytesMin  = 24 << 20 // and their bytes as sent (4 of the biggest); the rest are answered 429 until the minute is over
	sdkEnvelopeForwardBy = 15 * time.Second
)

var errEnvelopeTooBig = errors.New("body: one Sentry envelope, at most 6 MiB as sent and 20 MiB decompressed")

// postSDKEnvelope is POST /api/v1/telemetry/envelope: one Sentry envelope as its body, plain or with
// Content-Encoding gzip, at most telemetry.EnvelopeSentMost bytes as sent and telemetry.EnvelopeMost decompressed. 200 {"enabled": true} when it was
// forwarded or had nothing to forward; 200 {"enabled": false} while no backend is configured; 400 for a body that is
// not an envelope; 413 for one too big; 408 for a body that did not arrive whole (499 when the app left); 415 for
// another encoding; 422 when the backend refused it for good (any 4xx
// but 429: sending it again would not help); 429, with Retry-After and X-Sentry-Rate-Limits, when the device sent too
// much this minute or the backend says so; 502 only when it was not forwarded because the backend could not be
// reached or failed (5xx), so an SDK that keeps such an envelope to try again is right to.
func (h *Manager) postSDKEnvelope(w http.ResponseWriter, r *http.Request) {
	who := principalOf(r.Context())
	if who.Role != roleFull || who.Extension != "" || who.Paired {
		writeErrCode(w, http.StatusForbidden, "permission_denied", errors.New("the apps' envelopes come from the user's own apps"))
		return
	}
	if !telemetry.EnvelopesOn() {
		writeJSON(w, map[string]bool{"enabled": false})
		return
	}
	gzipped := false
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip":
		gzipped = true
	default:
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("body: plain or gzip"))
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, telemetry.EnvelopeSentMost))
	if err != nil {
		writeEnvelopeReadErr(w, r, err)
		return
	}
	if wait := h.sdkEnvelopes.take(who.Hub+"/"+who.ID, len(raw), time.Now()); wait > 0 {
		backOff(w, http.Header{"Retry-After": {strconv.Itoa(wait)}, "X-Sentry-Rate-Limits": {strconv.Itoa(wait) + "::organization"}})
		return
	}
	body := raw
	if gzipped {
		if body, err = gunzipEnvelope(raw); err != nil {
			if errors.Is(err, errEnvelopeTooBig) {
				writeErr(w, http.StatusRequestEntityTooLarge, err)
			} else {
				writeErr(w, http.StatusBadRequest, errors.New("body: gzip that does not decompress"))
			}
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), sdkEnvelopeForwardBy)
	defer cancel()
	status, back, err := telemetry.ForwardEnvelope(ctx, body)
	switch {
	case errors.Is(err, telemetry.ErrBadEnvelope):
		writeErr(w, http.StatusBadRequest, errors.New("body: one Sentry envelope"))
	case errors.Is(err, telemetry.ErrEnvelopesOff):
		writeJSON(w, map[string]bool{"enabled": false})
	case err != nil || status >= 500 || status < 200:
		writeErr(w, http.StatusBadGateway, errors.New("the Sentry-compatible backend could not take the envelope"))
	case status == http.StatusTooManyRequests:
		backOff(w, back)
	case status >= 300:
		// never the backend's own 401 or 403, which an app would take for its own credentials
		writeErr(w, http.StatusUnprocessableEntity, errors.New("the Sentry-compatible backend refused the envelope"))
	default:
		writeJSON(w, map[string]bool{"enabled": true})
	}
}

// writeEnvelopeReadErr answers a body that could not be read in full (#38076): 413 only when it was over
// telemetry.EnvelopeSentMost; apierr.StatusClientClosedRequest (499) when the app left, which nobody reads but the
// traffic log tells apart; else 408, a body cut short that the app may send again (an app reads 413 as "too big, drop
// it").
func writeEnvelopeReadErr(w http.ResponseWriter, r *http.Request, err error) {
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeErr(w, http.StatusRequestEntityTooLarge, errEnvelopeTooBig)
	case r.Context().Err() != nil:
		writeErr(w, apierr.StatusClientClosedRequest, errors.New("body: the app left before sending it all"))
	default:
		writeErr(w, http.StatusRequestTimeout, errors.New("body: the envelope did not arrive whole; send it again"))
	}
}

// gunzipEnvelope is raw decompressed, at most telemetry.EnvelopeMost bytes (errEnvelopeTooBig past that).
func gunzipEnvelope(raw []byte) ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	body, err := io.ReadAll(io.LimitReader(z, telemetry.EnvelopeMost+1))
	if err != nil {
		return nil, err
	}
	if len(body) > telemetry.EnvelopeMost {
		return nil, errEnvelopeTooBig
	}
	return body, nil
}

// backOff answers 429 with the headers the SDK reads to stop sending for a while (Retry-After, X-Sentry-Rate-Limits).
func backOff(w http.ResponseWriter, headers http.Header) {
	for name, values := range headers {
		if len(values) > 0 && values[0] != "" {
			w.Header().Set(name, values[0])
		}
	}
	writeErr(w, http.StatusTooManyRequests, errors.New("too many envelopes this minute"))
}

// sdkEnvelopeBudget is each device's envelopes and their bytes in the current minute.
type sdkEnvelopeBudget struct {
	mu     sync.Mutex
	minute int64
	sent   map[string][2]int // by device: envelopes, bytes
}

// take counts an envelope of size bytes from device at now, and says how many seconds it must wait first when that
// is one too many for the minute (0: it may go).
func (b *sdkEnvelopeBudget) take(device string, size int, now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m := now.Unix() / 60; m != b.minute || b.sent == nil {
		b.minute, b.sent = m, map[string][2]int{} // a new minute: every device starts again
	}
	got := b.sent[device]
	if got[0] >= sdkEnvelopesPerMin || got[1]+size > sdkEnvelopeBytesMin {
		return int(60 - now.Unix()%60)
	}
	b.sent[device] = [2]int{got[0] + 1, got[1] + size}
	return 0
}
