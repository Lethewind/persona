package recordingext

import (
	"net/http"

	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
)

func (a *recordingAPI) handleStop(w http.ResponseWriter, r *http.Request) {
	out, err := a.app.rooms.StopMeeting(r.Context(), r.PathValue("id"), meetingroom.StopOptions{})
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{State: string(out.State)})
}
