package voice

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// echoSettleCall is a protocol 2 call with external TTS whose speech endpoint answers each piece with six seconds of
// audio at once, so the app has that much to play from when it comes (gate.go "Barging in", #28961).
type echoSettleCall struct {
	t        *testing.T
	a        *app
	up       *fakeUpstream
	c        *websocket.Conn
	logs     *logCapture
	realtime bool
}

// openEchoSettleCall opens the call on the live dialect, or on the realtime one (which says when the user starts to
// speak: input_audio_buffer.speech_started). A piece that says "Stall" synthesizes nothing until it is cancelled; one
// that says "Next" is tagged 2222, any other 1111.
func openEchoSettleCall(t *testing.T, realtime bool) *echoSettleCall {
	t.Helper()
	ttsSrv := newMockTTSServer(t, `{"voices":["af_heart"]}`, func(w http.ResponseWriter, r *http.Request, req ttsSpeechRequest) {
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		w.WriteHeader(http.StatusOK)
		if strings.Contains(req.Input, "Stall") {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		tag := int16(1111)
		if strings.Contains(req.Input, "Next") {
			tag = 2222
		}
		_, _ = w.Write(taggedPCM(24000*6, tag))
	})
	hub := agentHub(t)
	conns := make(chan *websocket.Conn, 1)
	started := "session.start"
	if realtime {
		started = "session.update"
	}
	var once sync.Once
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] != started {
			return
		}
		once.Do(func() { conns <- c })
		typ := "session.started"
		if realtime {
			typ = "session.updated"
		}
		u.send(c, map[string]any{"type": typ, "session": map[string]any{"output_modalities": []string{"text"}}})
	})
	pl := ttsPlugin(t, up, ttsSrv, hub.server(t), func(c *Config) {
		if realtime {
			c.Providers[0].Dialect = "realtime"
			c.Providers[0].InputRate = 16000 // a.speak's frames
		}
	})
	logs := captureLog(t, pl)
	a := dialApp(t, pl, boundStart("a1", nil))
	a.until(ofType("ready"))
	var c *websocket.Conn
	select {
	case c = <-conns:
	case <-time.After(5 * time.Second):
		t.Fatal("no upstream session")
	}
	return &echoSettleCall{t: t, a: a, up: up, c: c, logs: logs, realtime: realtime}
}

// reply is a whole reply of the model's (text only): it begins, says text and is over on the upstream at once.
func (e *echoSettleCall) reply(id, text string) {
	if e.realtime {
		e.up.send(e.c, map[string]any{"type": "response.created", "response": map[string]any{"id": id}})
		e.up.send(e.c, map[string]any{"type": "response.output_text.delta", "delta": text})
		e.up.send(e.c, map[string]any{"type": "response.done", "response": map[string]any{"id": id}})
		return
	}
	e.up.send(e.c, replyLifecycleEvent(id, "response.created"))
	e.up.send(e.c, map[string]any{"type": "response.event", "delegation_id": id, "event": map[string]any{
		"type": "response.output_text.delta", "delta": text,
	}})
	e.up.send(e.c, replyLifecycleEvent(id, "response.completed"))
}

// playing has the model reply and waits until all of its speech has come to the app (the speech endpoint is done,
// reply{end}), the app's six seconds of it just begun.
func (e *echoSettleCall) playing() {
	e.t.Helper()
	e.reply("r1", "A few sentences read aloud.")
	e.a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyStart })
	e.a.heardAudio()
	e.a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyEnd })
}

// notCut: nothing the app sent so far has cleared the speech.
func (e *echoSettleCall) notCut(what string) {
	e.t.Helper()
	if e.a.clearedAfterInput() {
		e.t.Fatalf("%s cut the TTS speech off", what)
	}
}

// With TTS, voice in the app's audio in the first seconds of the speech playing (its echo, while the phone's echo
// canceller has not settled) does not cut the speech by itself, however often it reaches bargeMin. The service
// hearing the user too does: their caption or the model's next reply within bargeConfirm after the voice, or its own
// speech_started; so does voice that goes on for bargeSettling. Voice that began before any of the speech came (the
// user going on) and voice past the first ttsEchoSettle cut at bargeMin, as before (#28961).
func TestTTSBargeInEchoAtPlaybackStart(t *testing.T) {
	t.Run("echo-like voice at the start of the speech, with no word from the service, does not cut", func(t *testing.T) {
		e := openEchoSettleCall(t, false)
		e.playing()
		e.a.speak(600*time.Millisecond, true)
		e.a.speak(200*time.Millisecond, false)
		e.a.speak(700*time.Millisecond, true)
		e.notCut("echo of the speech's first second")
		e.logs.wait("into TTS speech (500ms of it): held until the service hears the user too or it lasts 1.5s")
		if lines := e.logs.lines(); hasLine(lines, "the user cut in on the model") {
			t.Fatalf("logged a cut-in: %q", lines)
		}
	})

	t.Run("the user's caption after the held voice cuts the speech", func(t *testing.T) {
		e := openEchoSettleCall(t, false)
		e.playing()
		e.a.speak(600*time.Millisecond, true)
		e.a.speak(200*time.Millisecond, false)
		e.notCut("voice before the service heard it")
		e.up.send(e.c, map[string]any{"type": "session.input_transcript.delta", "delta": "wait, stop there"})
		e.a.until(ofType("clear"))
		e.logs.wait("the user cut in on the model (their caption ", " after their voice, ", " into its speech): TTS speech is dropped")
	})

	t.Run("the model's next reply after the held voice cuts the speech, and the reply speaks", func(t *testing.T) {
		e := openEchoSettleCall(t, false)
		e.playing()
		e.a.speak(700*time.Millisecond, true)
		e.a.speak(200*time.Millisecond, false)
		e.notCut("voice before the service heard it")
		e.reply("r2", "Next: okay, go ahead.")
		e.a.until(ofType("clear"))
		e.logs.wait("the user cut in on the model (the model's next reply ", " after their voice")
		e.a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyStart })
		deadline := time.After(5 * time.Second)
		for {
			select {
			case fr := <-e.a.audio:
				if int16(binary.LittleEndian.Uint16(fr[:2])) == 2222 {
					return
				}
			case <-deadline:
				t.Fatal("the reply after the cut-in did not speak")
			}
		}
	})

	t.Run("a caption past bargeConfirm after the held voice does not cut", func(t *testing.T) {
		setVar(t, &bargeConfirm, time.Nanosecond) // any caption comes later than that after the voice
		e := openEchoSettleCall(t, false)
		e.playing()
		e.a.speak(600*time.Millisecond, true)
		e.a.speak(200*time.Millisecond, false)
		e.notCut("voice before the service heard it")
		e.up.send(e.c, map[string]any{"type": "session.input_transcript.delta", "delta": "a line said later"})
		e.a.until(func(f map[string]any) bool {
			return f["type"] == "transcript" && f["role"] == "user" && strings.Contains(fmt.Sprint(f["text"]), "a line said later")
		})
		e.notCut("a caption past bargeConfirm")
	})

	t.Run("voice that goes on for bargeSettling cuts without the service", func(t *testing.T) {
		e := openEchoSettleCall(t, false)
		e.playing()
		e.a.speak(1600*time.Millisecond, true)
		e.a.until(ofType("clear"))
		e.logs.wait("the user cut in on the model (1.5s of voice, ", " into its speech): TTS speech is dropped")
	})

	t.Run("the service's speech_started cuts the speech at once", func(t *testing.T) {
		e := openEchoSettleCall(t, true)
		e.playing()
		e.a.speak(600*time.Millisecond, true)
		e.notCut("voice before the service heard it")
		e.up.send(e.c, map[string]any{"type": "input_audio_buffer.speech_started"})
		e.a.until(ofType("clear"))
	})

	t.Run("voice past the speech's first seconds cuts at bargeMin", func(t *testing.T) {
		setVar(t, &ttsEchoSettle, time.Nanosecond) // the voice below begins later than that after the speech
		e := openEchoSettleCall(t, false)
		e.playing()
		e.a.speak(600*time.Millisecond, true)
		e.a.until(ofType("clear"))
		e.logs.wait("the user cut in on the model (500ms of voice, ", " into its speech): TTS speech is dropped")
	})

	t.Run("voice while the speech is synthesized, none of it played, cuts at bargeMin", func(t *testing.T) {
		e := openEchoSettleCall(t, false)
		e.reply("r1", "Stall: nothing of this is played yet.")
		e.a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyStart })
		e.a.speak(600*time.Millisecond, true)
		e.a.until(ofType("clear"))
		e.logs.wait("the user cut in on the model (500ms of voice, before its audio): TTS speech is dropped")
	})
}

func hasLine(lines []string, part string) bool {
	for _, l := range lines {
		if strings.Contains(l, part) {
			return true
		}
	}
	return false
}
