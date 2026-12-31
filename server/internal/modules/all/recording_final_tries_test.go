//go:build !persona_without_recording && !persona_without_openai_speech && !persona_without_task_workspace && !persona_core_only

package all

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/procdrain"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What the final pass keeps between its tries goes through the real knowledge base here, which stores of meeting.json
// only what the core knows. These tests are the reason: a count of failed tries that was lost there had a service that
// failed asked again every minute, for good.

// refused is a speech server that takes the audio and fails.
func refused(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, `{"error":{"message":"the model failed"}}`, http.StatusBadRequest)
}

func (h *recordingHub) answerWith(speech http.HandlerFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked, h.speech = 0, speech
}

func (h *recordingHub) requests() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked
}

func (h *recordingHub) drain(action extension.DrainAction) extwire.ExtensionDrainReport {
	return h.drainWithin(action, 4000) // as a hub that stops gives it
}

func (h *recordingHub) drainWithin(action extension.DrainAction, ms int) extwire.ExtensionDrainReport {
	return h.ext.DrainExtensions(h.t.Context(), extwire.ExtensionDrainRequest{Action: action, TimeoutMS: ms,
		ExtensionIDs: []wireids.ExtensionID{"recording"}})
}

func (h *recordingHub) state() string {
	raw, _ := os.ReadFile(filepath.Join(h.kb, kb.KindRecording, hubMeeting, "meeting.json"))
	var m recordingwire.Meeting
	_ = json.Unmarshal(raw, &m)
	if m.Transcription == nil {
		return ""
	}
	return m.Transcription.State
}

// finishing is a meeting that was heard live and is over, from when on speech answers.
func (h *recordingHub) finishing(speech http.HandlerFunc) {
	h.t.Helper()
	c := h.speaking()
	h.sendText(c, `{"type":"end","at":2}`)
	for { // the hub closes the connection once the live job is over
		if _, _, err := c.Read(h.t.Context()); err != nil {
			break
		}
	}
	if got := h.liveText(); got != "the last words" {
		h.t.Fatalf("live text = %q, want the last words", got)
	}
	h.answerWith(speech)
	h.ok("PUT", "/api/v1/recordings/"+hubMeeting, fmt.Sprintf(`{"revision":2,"started_at":%q,"duration":2,"language":"en-US","device":"phone",
		"title":"Hub","bookmarks":[],"segments":[],"complete":true,"kind":"meeting","room":{"attendance":"off"},"private":false,
		"transcription":"hub","timeline":{"roles":[],"speaking":[]}}`, time.Now().UTC().Format(time.RFC3339)))
}

// failed waits until the n-th request failed and what the pass made of it is stored.
func (h *recordingHub) failed(n int) {
	h.t.Helper()
	h.eventually(fmt.Sprintf("request %d", n), func() bool { return h.requests() >= n })
	h.eventually("the end of the try", func() bool {
		report := h.drain(extension.DrainActionStatus)
		return len(report.Extensions) == 1 && !report.Extensions[0].Result.Committing
	})
}

// tryAgain has the next try start now instead of after its minutes, in the same process.
func (h *recordingHub) tryAgain() {
	h.t.Helper()
	if report := h.drain(extension.DrainActionDrain); !report.Drained {
		h.t.Fatalf("drain = %+v", report)
	}
	h.drain(extension.DrainActionResume)
}

// ended checks that the pass made its live text final after want requests, and asks no more.
func (h *recordingHub) ended(want int) {
	h.t.Helper()
	if state, got := h.state(), h.requests(); state != "final" || got != want {
		h.t.Fatalf("state %q after %d requests, want final after %d", state, got, want)
	}
	h.tryAgain()
	h.failed(want)
	if got := h.requests(); got != want {
		h.t.Fatalf("%d requests after the end, want %d", got, want)
	}
}

// A service that keeps failing is asked three times in all.
func TestAServiceThatKeepsFailingIsAskedThreeTimes(t *testing.T) {
	t.Parallel()
	h := newRecordingHub(t)
	h.finishing(refused)
	h.failed(1)
	h.tryAgain()
	h.failed(2)
	h.tryAgain()
	h.failed(3)
	h.ended(3)
}

// Restarts change nothing of that: one between two tries forgets no failure, and one in the middle of a try is none.
func TestRestartsDoNotChangeHowOftenAFailingServiceIsAsked(t *testing.T) {
	// Runs serially because it temporarily lowers the package-level procdrain.RestartWait.
	saved := procdrain.RestartWait
	t.Cleanup(func() { procdrain.RestartWait = saved }) // after the hub stopped
	h := newRecordingHub(t)
	restart := func(drainMS int) {
		h.t.Helper()
		h.drainWithin(extension.DrainActionDrain, drainMS)
		h.ok("POST", "/api/v1/extensions/recording/-/restart", `{}`)
	}
	h.finishing(refused)
	h.failed(1)
	hung := make(chan struct{}, 8)
	h.mu.Lock()
	h.speech = func(_ http.ResponseWriter, r *http.Request) {
		hung <- struct{}{}
		<-r.Context().Done()
	}
	h.mu.Unlock()
	restart(4000)
	select {
	case <-hung:
	case <-time.After(30 * time.Second):
		t.Fatal("no try after the restart")
	}
	h.mu.Lock()
	h.speech = refused
	h.mu.Unlock()
	// The try under way never ends: however long the restart waits for it, it is cut off.
	procdrain.RestartWait = time.Second
	restart(1000)
	h.failed(3) // the second failure
	h.tryAgain()
	h.failed(4)
	h.ended(4) // three failed, one was cut off
}

// The core keeps every field of a meeting's transcription that the extension writes.
func TestTheCoreKeepsTheTranscriptionTheExtensionWrites(t *testing.T) {
	fields := func(v any) map[string]bool {
		out := map[string]bool{}
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			out[name] = true
		}
		return out
	}
	core := fields(recordingwire.MeetingTranscription{})
	for name := range fields(docwriter.TranscriptionInfo{}) {
		if !core[name] {
			t.Errorf("transcription.%s is lost at the first write of meeting.json", name)
		}
	}
}
