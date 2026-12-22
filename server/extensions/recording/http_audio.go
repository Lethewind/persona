package recordingext

import (
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

func (a *recordingAPI) registerAudioRoutes() {
	const root = recordingAPIPrefix
	a.mux.HandleFunc("PUT "+root+"/{id}/audio", capabilityUnavailable("recording_audio_upload"))
	a.mux.HandleFunc("PUT "+root+"/day-audio-upload", capabilityUnavailable("day_audio_upload_setting"))
	a.mux.HandleFunc("POST "+root+"/{id}/audio/complete", a.handleDayAudioComplete)
	a.mux.HandleFunc("GET "+root+"/{id}/audio", capabilityUnavailable("recording_audio_socket"))
}

func (a *recordingAPI) handleDayAudioComplete(w http.ResponseWriter, r *http.Request) {
	result, err := a.app.kb.DayAudioSeal(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDayAudioError(w, err)
		return
	}
	held := result.Held
	if held == nil {
		held = [][2]float64{}
	}
	writeJSON(w, http.StatusOK, struct {
		Held                [][2]float64 `json:"held"`
		AudioUploadComplete bool         `json:"audio_upload_complete"`
		AudioSealedAt       string       `json:"audio_sealed_at,omitempty"`
		AudioUntil          string       `json:"audio_until,omitempty"`
	}{
		Held: held, AudioUploadComplete: true,
		AudioSealedAt: formatRecordingTime(result.Meta.SealedAt),
		AudioUntil:    formatRecordingTime(result.Meta.Until),
	})
}

func formatRecordingTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func writeDayAudioError(w http.ResponseWriter, err error) {
	var bridge *kbport.Error
	if !errors.As(err, &bridge) {
		writeRecordingError(w, err)
		return
	}
	switch bridge.Code() {
	case "not_found":
		writeAPIError(w, http.StatusNotFound, "not_found", "recording was not found")
	case "no_day_audio":
		writeAPIError(w, http.StatusConflict, "no_day_audio", "recording has no active day-audio window")
	case "audio_changed":
		writeAPIError(w, http.StatusConflict, "audio_changed", "day-audio spans changed since they were read")
	case "final":
		writeAPIError(w, http.StatusConflict, "final", "day-audio window is already final")
	case "expired":
		writeAPIError(w, http.StatusGone, "expired", "recording has expired")
	case "kb_read_only":
		writeAPIError(w, http.StatusForbidden, "kb_read_only", "knowledge base is read-only")
	default:
		writeAPIError(w, http.StatusServiceUnavailable, "kb_unavailable", "day-audio state is unavailable")
	}
}
