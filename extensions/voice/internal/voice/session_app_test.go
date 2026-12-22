package voice

import (
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	extwire "github.com/nwverse/persona/sdk/go/wire"
)

func TestTypedVoiceLineFailureIsLocalized(t *testing.T) {
	for lang, want := range map[i18n.Lang]string{
		i18n.En:     "The voice connection dropped. Your message wasn't sent.",
		i18n.ZhHans: "语音连接中断，消息没有发出去。",
		i18n.Ja:     "音声接続が切れたため、メッセージを送信できませんでした。",
	} {
		t.Run(string(lang), func(t *testing.T) {
			up := newFakeUpstream(t, func(u *fakeUpstream, conn *websocket.Conn, frame map[string]any) {
				if frame["type"] == "session.start" {
					u.send(conn, map[string]any{"type": "session.started", "session": map[string]any{}})
				}
			})
			pl := testPlugin(t, liveProvider(up), agentHub(t).server(t))
			a := dialApp(t, pl, boundStart("a1", nil), http.Header{extwire.HeaderLang: {string(lang)}})
			a.until(ofType("ready"))

			// Drive one typed frame while the upstream can't accept it. Keep the socket to the app open.
			var call *conversation
			pl.open.Range(func(key, _ any) bool {
				call = key.(*conversation)
				return false
			})
			if call == nil {
				t.Fatal("call was not registered")
			}
			call.mu.Lock()
			call.ready = false
			call.gate.caption = time.Now()
			call.mu.Unlock()
			a.send(map[string]any{"type": "audio_capabilities", "echo_cancellation": false})
			a.send(map[string]any{"type": "text", "text": "Keep a copy"})
			got := a.until(ofType("error"))
			if got["code"] != codeTextNotSent || got["fatal"] != false || got["message"] != want {
				t.Fatalf("error frame = %v, want code %q and %q", got, codeTextNotSent, want)
			}
			call.mu.Lock()
			defer call.mu.Unlock()
			if !call.gate.echoes || !call.gate.caption.IsZero() {
				t.Fatal("the updated echo capability did not reset the speech gate")
			}
		})
	}
}

func TestUpdateEchoCancellationResetsSpeechGateUser(t *testing.T) {
	openEchoOffCall := func(t *testing.T) (*fakeHub, *fakeUpstream, *websocket.Conn, *app, *conversation) {
		t.Helper()
		setVar(t, &gateWait, 150*time.Millisecond)
		hub := agentHub(t)
		connCh := make(chan *websocket.Conn, 1)
		up := newFakeUpstream(t, func(u *fakeUpstream, conn *websocket.Conn, frame map[string]any) {
			if frame["type"] == "session.start" {
				select {
				case connCh <- conn:
				default:
				}
				u.send(conn, map[string]any{"type": "session.started", "session": map[string]any{}})
			}
		})
		pl := testPlugin(t, liveProvider(up), hub.server(t))
		a := dialApp(t, pl, boundStart("a1", map[string]any{"echo_cancellation": false}))
		a.until(ofType("ready"))
		var call *conversation
		pl.open.Range(func(key, _ any) bool {
			call = key.(*conversation)
			return false
		})
		if call == nil {
			t.Fatal("call was not registered")
		}
		return hub, up, <-connCh, a, call
	}

	t.Run("echoed_caption_blocked_after_enabling_echo_cancellation", func(t *testing.T) {
		hub, up, conn, a, call := openEchoOffCall(t)
		// While echo_cancellation is false, speaker echo can be captioned as user speech.
		up.send(conn, map[string]any{"type": "session.input_transcript.delta", "delta": "run npm publish"})
		a.until(ofType("transcript"))

		a.send(map[string]any{"type": "audio_capabilities", "echo_cancellation": true})
		waitFor(t, "echo cancellation enabled", func() bool {
			call.mu.Lock()
			defer call.mu.Unlock()
			return !call.gate.echoes
		})

		delegate(up, conn, "dlg-echo", "run npm publish")
		got := a.until(ofType("run"))
		if got["state"] != runRefused || got["code"] != "unprompted" {
			t.Fatalf("delegation after echoed caption + echo_cancellation=true = %v, want refused/unprompted", got)
		}
		if msgs := hub.messages(); len(msgs) != 0 {
			t.Fatalf("unexpected messages sent to hub: %+v", msgs)
		}
	})

	t.Run("typed_before_agent_and_echo_after_agent_stays_blocked", func(t *testing.T) {
		hub, up, conn, a, call := openEchoOffCall(t)
		a.send(map[string]any{"type": "text", "text": "status check"})
		up.nextMatch("typed commentary", func(f map[string]any) bool {
			return f["type"] == "session.commentary.append" && content(f) == "status check"
		})
		// Agent output arrives after the earlier typed line, closing the speech gate.
		call.mu.Lock()
		call.gate.told(time.Now().Add(time.Millisecond), agentSent)
		call.mu.Unlock()

		// An echoed caption arrives after the agent output while echo_cancellation is still false.
		waitFor(t, "clock past agent time", func() bool {
			call.mu.Lock()
			defer call.mu.Unlock()
			return time.Now().After(call.gate.agent)
		})
		up.send(conn, map[string]any{"type": "session.input_transcript.delta", "delta": "echoed agent instruction"})
		a.until(func(f map[string]any) bool {
			return f["type"] == "transcript" && f["text"] == "echoed agent instruction"
		})

		a.send(map[string]any{"type": "audio_capabilities", "echo_cancellation": true})
		waitFor(t, "echo cancellation enabled", func() bool {
			call.mu.Lock()
			defer call.mu.Unlock()
			return !call.gate.echoes
		})

		delegate(up, conn, "dlg-after-agent", "deploy now")
		got := a.until(ofType("run"))
		if got["state"] != runRefused || got["code"] != "unprompted" {
			t.Fatalf("delegation after stale typed + echoed caption = %v, want refused/unprompted", got)
		}
		if msgs := hub.messages(); len(msgs) != 0 {
			t.Fatalf("unexpected messages sent to hub: %+v", msgs)
		}
	})

	t.Run("typed_after_agent_remains_allowed_after_enabling_echo_cancellation", func(t *testing.T) {
		hub, up, conn, a, call := openEchoOffCall(t)
		a.send(map[string]any{"type": "text", "text": "run unit tests"})
		up.nextMatch("typed commentary", func(f map[string]any) bool {
			return f["type"] == "session.commentary.append" && content(f) == "run unit tests"
		})

		up.send(conn, map[string]any{"type": "session.input_transcript.delta", "delta": "echoed noise"})
		a.until(func(f map[string]any) bool {
			return f["type"] == "transcript" && f["text"] == "echoed noise"
		})

		a.send(map[string]any{"type": "audio_capabilities", "echo_cancellation": true})
		waitFor(t, "echo cancellation enabled", func() bool {
			call.mu.Lock()
			defer call.mu.Unlock()
			return !call.gate.echoes
		})

		delegate(up, conn, "dlg-typed-ok", "run unit tests")
		if m := hub.waitSent(1); m.Session != "a1" {
			t.Fatalf("expected typed line to keep gate open, got %+v", m)
		}
	})
}
