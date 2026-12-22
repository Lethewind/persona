package voice

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
)

// What the upstream model is told of the avatar's face (docs/assistant/voice.md 5.13 "What the model is told",
// voice/avatar): that the user's screen shows its image, an animated face made from a portrait whose lips move with its
// voice while the video plays. How a session learns it depends on its wire:
//
//   - One whose service takes new instructions within a session (instructionsUpdater: the realtime dialect) is told
//     exactly: the line is in while the face is shown (avatarShown), and the session is told again at each change.
//   - The others (live, codex, Volcengine) are told once, as the session starts, and keep it for the session's life:
//     the line is in when the face is expected on screen then (avatarOnScreen), without waiting for its first video
//     frame, which a call's first session nearly always starts before. A change waits for the next session (a
//     reconnect, a wake): nothing put into a running session is sure to stay unspoken (docs/lessons/voice.md
//     "Implementation reminders"), so the avatar going away within one is not said there.

// avatarShown: the user sees the avatar's video now (mu held): the app asked for the avatar and the extension has one
// (c.av), its session is live (its first video frame came), and the app shows its video (the last avatar_view said
// on: the call page in front, its Show Avatar on, and no Reduce Motion or Low Power fallback).
func (c *conversation) avatarShown() bool {
	return c.av != nil && c.av.state == avatarLive && c.av.view
}

// avatarOnScreen: the user's screen is expected to show the avatar's image now (mu held): the app asked for the avatar
// and the extension has one, the avatar is not off (starting counts: its picture shows until its video does), and the
// app has not said it stopped showing it: no avatar_view yet (an app sends its first after ready, after the call's first
// session started), its last one said on, or its last off came while the avatar was off (it says again once the avatar
// starts, which a wake races).
func (c *conversation) avatarOnScreen() bool {
	a := c.av
	return a != nil && a.state != avatarOff && (a.view || !a.viewSaid || a.viewWhileOff)
}

// avatarAtStart is whether a session starting now on wire w is told the face is on screen (mu held).
func (c *conversation) avatarAtStart(w wire) bool {
	if _, ok := w.(instructionsUpdater); ok {
		return c.avatarShown()
	}
	return c.avatarOnScreen()
}

// instructionsUpdater is a wire whose service takes new instructions within a session: the realtime dialect's
// session.update. The live dialect's refuses them (immutable_field_update, docs/lessons/voice.md "Errors"); the codex
// and Volcengine dialects are not known to take them.
type instructionsUpdater interface {
	newInstructions(s string) any
}

// avatarTold is what the upstream session up was told of the face: shown, and its instructions with the face line
// and without it (both "" on a session that is never told again: a wire that takes no new instructions, a call
// without the avatar, a meeting call).
type avatarTold struct {
	up            upLink
	shown         bool
	with, without string
}

// avatarToldAt notes what session up is told as it starts (instructions, for in and tools): whether the face is shown,
// and, where it can be told again, its instructions the other way.
func (c *conversation) avatarToldAt(up upLink, w wire, in prompts.VoiceInstructions, tools []string, instructions string) {
	c.mu.Lock()
	again := c.av != nil
	c.mu.Unlock()
	told := avatarTold{up: up, shown: in.Avatar}
	if _, ok := w.(instructionsUpdater); ok && again && c.meeting == nil {
		other := in
		other.Avatar = !in.Avatar
		told.with, told.without = instructions, c.instructions(other, tools)
		if !in.Avatar {
			told.with, told.without = told.without, told.with
		}
	}
	c.mu.Lock()
	c.faceTold = told
	c.mu.Unlock()
}

// avatarTellLocked has the current upstream session told again when whether the face is shown changed since it was
// told (mu held): at once where its wire takes new instructions, never elsewhere.
func (c *conversation) avatarTellLocked() {
	if c.up == nil || !c.ready || c.faceTold.up != c.up || c.faceTold.with == "" || c.faceTold.shown == c.avatarShown() {
		return
	}
	go c.avatarTell(c.up)
}

// avatarTell sends session up its instructions as the face is now, if that still differs from what it was told. One
// at a time, each as things are when it goes, so the last one sent is the last state.
func (c *conversation) avatarTell(up upLink) {
	c.faceTellMu.Lock()
	defer c.faceTellMu.Unlock()
	c.mu.Lock()
	shown, t := c.avatarShown(), &c.faceTold
	u, ok := c.w.(instructionsUpdater)
	if !ok || c.closed || !c.ready || c.up != up || t.up != up || t.with == "" || t.shown == shown {
		c.mu.Unlock()
		return
	}
	t.shown = shown
	text, what := t.without, "not shown"
	if shown {
		text, what = t.with, "shown"
	}
	n := sessionNo(c.gen)
	c.mu.Unlock()
	if err := c.writeUp(up, u.newInstructions(text)); err != nil {
		c.logf("upstream: session %d: could not tell it the avatar's face is %s: %v", n, what, err)
		return
	}
	c.logf("upstream: session %d told the avatar's face is %s", n, what)
}
