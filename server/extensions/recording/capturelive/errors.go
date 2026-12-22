package capturelive

import (
	"errors"
	"fmt"
	"net/http"
)

// Stable machine-readable wire codes. They mirror the codes the Core
// CaptureBridgeError.Unwrap switch and the legacy recording module emit.
const (
	codeUnauthorized       = "unauthorized"
	codeNoCapture          = "no_capture"
	codeDeleted            = "deleted"
	codeRecordingDeleted   = "recording_deleted"
	codeExpired            = "expired"
	codeTranscriptExpired  = "transcript_expired"
	codeFinal              = "final"
	codeTranscriptionFinal = "transcription_final"
	codeStopped            = "stopped"
	codeRecordingStopped   = "recording_stopped"
	codeAudioFull          = "audio_full"
	codeBadAudio           = "bad_audio"
	codeBadFrame           = "bad_frame"
	codeInvalidRequest     = "invalid_request"
	codeReadOnly           = "read_only"
	codeKBReadOnly         = "kb_read_only"
	codeNotFound           = "not_found"
	codeQuiescing          = "quiescing"
	codeUnavailable        = "unavailable"
	codeCapabilityDisabled = "capability_disabled"
	codeFeedUnavailable    = "feed_unavailable"
)

// ErrQuiescing is returned by new admission while the service is draining.
var ErrQuiescing = errors.New("capturelive: service is quiescing")

// ErrCapabilityDisabled says an optional handler was not injected.
var ErrCapabilityDisabled = errors.New("capturelive: capability is not enabled")

// wireError is the classified failure every JSON endpoint renders as
// {"error":"<code>","message":"..."}. Its fields are unexported so the package
// adds no exported record to the domain ratchets; callers classify with
// errors.As and the accessors.
type wireError struct {
	status  int
	code    string
	message string
	cause   error
}

func (e *wireError) Error() string {
	if e.code != "" {
		return "capturelive: " + e.code + ": " + e.message
	}
	if e.cause != nil {
		return "capturelive: " + e.cause.Error()
	}
	return "capturelive: request failed"
}

func (e *wireError) Unwrap() error { return e.cause }

// Status is the HTTP status the error renders with.
func (e *wireError) Status() int { return e.status }

// Code is the stable wire code.
func (e *wireError) Code() string { return e.code }

// Message is the human-readable detail.
func (e *wireError) Message() string { return e.message }

func newWireError(status int, code, message string) *wireError {
	return &wireError{status: status, code: code, message: message}
}

func wrapWireError(status int, code, message string, cause error) *wireError {
	return &wireError{status: status, code: code, message: message, cause: cause}
}

// asWireError extracts a *wireError.
func asWireError(err error) (*wireError, bool) {
	var we *wireError
	if errors.As(err, &we) {
		return we, true
	}
	return nil, false
}

// classify maps a port/store sentinel to the stable CaptureBridge wire code and
// HTTP status. The order follows the Core client's Unwrap table and the legacy
// module's writeMeetingError statuses.
func classify(err error) *wireError {
	if err == nil {
		return nil
	}
	if we, ok := asWireError(err); ok {
		return we
	}
	switch {
	case errors.Is(err, ErrQuiescing):
		return newWireError(http.StatusServiceUnavailable, codeQuiescing, "capture is draining")
	case errors.Is(err, ErrCapabilityDisabled):
		return newWireError(http.StatusNotImplemented, codeCapabilityDisabled, "this capture capability is not enabled")
	}
	// Port sentinels are matched by message-independent marker errors the
	// adapters normalize into classified wireError values; this fallback keeps
	// unexpected failures bounded without leaking internals.
	return newWireError(http.StatusInternalServerError, codeUnavailable, "capture operation failed")
}

// badRequest builds a 400 invalid_request error.
func badRequest(message string) *wireError {
	return newWireError(http.StatusBadRequest, codeInvalidRequest, message)
}

// errorBody is the exact JSON error envelope the Core client decodes.
type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func (e *wireError) body() errorBody {
	return errorBody{Error: e.code, Message: e.message}
}

// String helpers keep validation messages allocation-light at call sites.
func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }
