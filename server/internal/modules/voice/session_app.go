package voice

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// readApp pumps the app's frames until it hangs up.
func (c *conversation) readApp() {
	for {
		typ, b, err := c.app.Read(c.ctx)
		if err != nil {
			if c.ctx.Err() != nil {
				c.ending("the call's socket to the app failed")
			} else {
				c.ending(appGone(err))
			}
			return
		}
		if typ == websocket.MessageBinary {
			ms, now := meanSquare(b), time.Now()
			c.mu.Lock()
			if !c.talkGate(len(b)) { // a meeting call outside a Talk span: the model hears none of it (meeting.go)
				c.mu.Unlock()
				continue
			}
			if c.sus.onHold { // the user is on another call: none of it is for the model, nor kept for the wake (suspend.go)
				c.mu.Unlock()
				continue
			}
			up, ready, w := c.up, c.ready, c.w
			voiced := c.pace.heard(now, ms)
			held := c.held(b, voiced) // paused or waking: kept for the next session (suspend.go)
			c.heardOwn(now, voiced, len(b), held, ready)
			if !held {
				c.cutIn(now, voiced, len(b))
				c.listenHeardLocked(now, b, voiced) // the call's listener, when it has one (avatar_listen.go)
			}
			c.mu.Unlock()
			if !held && ready && len(b) > 0 {
				_ = c.writeUp(up, w.audio(b)) // a stuck session: its reader sees the close and lost runs
			}
			continue
		}
		var msg struct {
			Type             string                         `json:"type"`
			Text             string                         `json:"text"`
			ID               string                         `json:"id"`
			ClearDraft       string                         `json:"clear_draft"`
			On               bool                           `json:"on"`
			EchoCancellation *bool                          `json:"echo_cancellation"`
			ReplyID          int                            `json:"reply_id"`
			PlayedMS         int64                          `json:"played_ms"`
			Artifacts        []prompts.VoiceMeetingArtifact `json:"artifacts"`
		}
		if c.dictation || json.Unmarshal(b, &msg) != nil {
			continue // dictation takes microphone audio only: no call controls, typed turns, holds or resends
		}
		switch msg.Type {
		case "interrupt":
			c.mu.Lock()
			now := time.Now()
			c.cancelMeetingHoldingLocked()
			c.dropAudio, c.lastAudio, c.cutAt = true, now, time.Time{}
			c.pace.drop(now) // the app drops what it had not played
			c.barge = barge{}
			if c.tts != nil {
				c.ttsCutLocked(now, false) // clear and closeReply happen right below
			} else if c.av == nil && !c.replyVoiced && c.asst != nil && c.asst.source == "transcript" {
				// A transcript can precede the first audio frame. Close its line empty.
				c.asst.text = ""
			}
			c.closeAsst()
			c.clearApp()
			if o := c.pace.out; o.told && c.av == nil {
				c.logf("interrupt: reply %d heard %dms of %dms sent", o.id, durMS(o.heard), durMS(o.sent))
			}
			c.closeReply(true)
			c.mu.Unlock()
		case "playout": // what the app played of a reply (feature playout); an avatar plays on its own clock
			c.mu.Lock()
			if c.av == nil {
				c.pace.report(time.Now(), msg.ReplyID, time.Duration(msg.PlayedMS)*time.Millisecond)
			}
			c.mu.Unlock()
		case "text":
			text := strings.TrimSpace(msg.Text)
			if text == "" {
				continue
			}
			c.count(func(l *callLog) { l.typed++ })
			c.mu.Lock()
			c.closeUser()
			c.userText(text, true, true, time.Now())
			c.gate.user = time.Now()
			c.gate.typed = c.gate.user
			w := c.w
			held := c.holdText(text) // paused or waking: it wakes the upstream, and goes to the next session (suspend.go)
			if !held && c.ready && c.up != nil {
				c.owe(c.gate.user, owedTyped, false) // the model owes it an answer (nudge.go); a held one, once it is sent
			}
			c.mu.Unlock()
			if !held && !c.sendUp(-1, w.text(text)) {
				c.failCode(codeTextNotSent, i18n.T(c.language(), "voice-session.text_not_sent"), false)
			}
		case "audio_capabilities":
			if c.version >= 2 && msg.EchoCancellation != nil {
				c.updateEchoCancellation(*msg.EchoCancellation)
			}
		case "talk":
			c.talkFrame(msg.On) // a Talk span opens or closes (meeting.go)
		case "meeting_context":
			c.meetingContextFrame(msg.Artifacts) // live shared meeting materials (meeting.go)
		case "avatar_view":
			c.avatarView(msg.On) // the app shows the avatar's video or stops (avatar_stage.go)
		case "hold":
			c.holdFrame(msg.On) // the call goes on hold or comes back (suspend.go, #9290)
		case "resend":
			// The user tapped "Resend" / "Clear and send" under a run a 409 refused (protocol 2): their own act, not the model's,
			// so not held to the user-speech gate.
			if c.version >= 2 && msg.ID != "" {
				c.runs.resend(msg.ID, msg.ClearDraft)
			}
		}
	}
}

func (c *conversation) updateEchoCancellation(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.aec = on
	if c.gate.echoes != !on {
		c.gate.echoes = !on
		c.gate.caption = time.Time{}
		c.gate.user = c.gate.typed
		c.barge, c.bargeHeld = barge{}, time.Time{}
	}
}

// heardOwn takes a frame of the app's audio, n bytes long, voiced or not, arrived at now (mu held): the user's own
// voice for spokeVoice (ownVoice) is the user speaking for the user-speech gate, once it reaches the model. Sent as it
// comes when the upstream is up (ready); kept while it is paused or waking (held), it counts once it reaches the woken
// session (flushRing), as a line typed meanwhile does; dropped (no session: reconnecting), it does not count.
func (c *conversation) heardOwn(now time.Time, voiced bool, n int, held, ready bool) {
	if !c.own.add(now, voiced, c.frameLen(n), c.pace.playEnd) {
		return
	}
	switch {
	case held:
		c.sus.spoke = true
	case ready:
		c.gate.voice = now
	}
}

// frameLen is how long n bytes of the app's audio play (0 before its rate is known).
func (c *conversation) frameLen(n int) time.Duration {
	if c.p == nil {
		return 0
	}
	rate := c.p.inputRate()
	if rate <= 0 {
		return 0
	}
	return time.Duration(n/2) * time.Second / time.Duration(rate)
}

// cutIn takes a frame of the app's audio, n bytes long, voiced or not (mu held): the user talking over the model's
// speech for bargeMinNow drops what the app has not played of it (gate.go "Barging in"; protocol 2 only). Without TTS
// it runs on an upstream that does not signal its own interruptions, or with echo cancellation said on. With TTS (its
// speech plays seconds past the upstream's text) it stays armed while TTS is active or playing, unless the app records
// without echo cancellation; a stretch in the speech's first ttsEchoSettle waits for confirmCutIn or bargeSettling.
func (c *conversation) cutIn(now time.Time, voiced bool, n int) {
	if c.version < 2 || c.p == nil || c.p.inputRate() <= 0 {
		return
	}
	d := c.frameLen(n)
	if c.tts != nil {
		if c.gate.echoes || !c.ttsPlaying(now) {
			c.barge, c.bargeHeld = barge{}, time.Time{}
			return
		}
		if voiced && c.barge.voiced == 0 {
			c.bargeFrom = now
		}
		talked := c.barge.add(voiced, d)
		if talked < c.bargeMinNow() {
			return
		}
		if talked < bargeSettling && c.echoSettling() {
			if voiced {
				if c.bargeHeld.Before(c.bargeFrom) { // once a stretch
					c.logf("voice %v into TTS speech (%v of it): held until the service hears the user too or it lasts %v",
						logDur(c.bargeFrom.Sub(c.ttsRunAt)), talked.Round(10*time.Millisecond), bargeSettling)
				}
				c.bargeHeld = now
			}
			return
		}
		c.ttsCutIn(now, talked.Round(10*time.Millisecond).String()+" of voice")
		return
	}
	talked := c.barge.add(voiced, d)
	if talked < c.bargeMinNow() || c.signals && !c.aec || c.dropAudio || !now.Before(c.pace.playEnd) {
		return
	}
	if c.signals {
		// With echo cancellation the energy rule clears first; the upstream's own response.incomplete only ends the
		// reply when it comes (evInterrupted: already cut).
		c.logf("the user cut in on the model (%v of voice, echo cancelled): its speech is dropped before the service says so",
			talked.Round(10*time.Millisecond))
	} else {
		c.logf("the user cut in on the model (%v of voice): its speech is dropped", talked.Round(10*time.Millisecond))
	}
	c.cancelMeetingHoldingLocked()
	c.barge = barge{}
	c.dropAudio, c.lastAudio, c.cutAt = true, now, now
	c.pace.drop(now) // the app drops what it had not played
	c.closeAsst()
	c.clearApp()
	c.closeReply(true)
}

// echoSettling: the energy rule's stretch began in the first ttsEchoSettle of the app's playing TTS speech, when the
// phone's echo canceller may still let that speech through (mu held). One that began before it is the user going on;
// a continuous meeting call's audio is the room's from a meeting service, which does not send its own voice back.
func (c *conversation) echoSettling() bool {
	if c.meeting != nil && c.meeting.continuous {
		return false
	}
	settle := ttsEchoSettle
	if c.aec {
		settle = ttsEchoSettleAEC
	}
	return !c.ttsRunAt.IsZero() && !c.bargeFrom.Before(c.ttsRunAt) && c.bargeFrom.Sub(c.ttsRunAt) < settle
}

// bargeMinNow is how long a stretch of the user's voice cuts the model off (mu held): bargeMinAEC when the app said it
// records with echo cancellation, else bargeMin (gate.go "Barging in", #33179).
func (c *conversation) bargeMinNow() time.Duration {
	if c.aec {
		return bargeMinAEC
	}
	return bargeMin
}

// confirmCutIn: the service heard the user (by: their caption, the model's next reply) within bargeConfirm of voice
// the energy rule held back while TTS speech still plays (mu held): it was them, and the speech is dropped.
func (c *conversation) confirmCutIn(now time.Time, by string) {
	if c.bargeHeld.IsZero() || c.gate.echoes || now.Sub(c.bargeHeld) > bargeConfirm || !c.ttsPlaying(now) {
		return
	}
	c.ttsCutIn(now, by+" "+logDur(now.Sub(c.bargeHeld)).String()+" after their voice")
}

// ttsCutIn drops the TTS speech the user cut in on (mu held); why is what told, for the log, with how far into the
// speech the app was (as the extension sent it) or that none of it had come yet. The avatar's speech comes at real
// time, so between two of its packets the app may have nothing queued (jitter): its reply is still under way.
func (c *conversation) ttsCutIn(now time.Time, why string) {
	into := "before its audio"
	if (now.Before(c.pace.playEnd) || c.avatarHeard()) && !c.ttsRunAt.IsZero() {
		into = logDur(now.Sub(c.ttsRunAt)).String() + " into its speech"
	}
	c.logf("the user cut in on the model (%s, %s): TTS speech is dropped", why, into)
	c.cancelMeetingHoldingLocked()
	c.barge = barge{}
	c.pace.drop(now) // the app drops what it had not played
	c.ttsCutLocked(now, true)
	c.closeAsst()
}

// replyAfterCut: after the energy rule cut the model off (cutAt), audio coming now is its next reply, not the rest of the
// one it dropped (mu held): the user has been quiet replyAfterVoice, and what came before has paused for cutGap (gate.go
// "Barging in"). The reply to a short cut-in comes before the 1.5 s pause that ends a drop otherwise.
func (c *conversation) replyAfterCut(now time.Time) bool {
	return !c.cutAt.IsZero() && now.Sub(c.pace.voice) >= replyAfterVoice && now.Sub(c.lastAudio) >= cutGap
}
