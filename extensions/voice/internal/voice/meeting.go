package voice

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
)

// Meeting calls (#3862 phase 4; docs/assistant/meeting-minutes.md "Phase 4: realtime voice in the meeting",
// docs/assistant/voice.md "Meeting calls"). The iPhone holds one call for a whole meeting, on the recorder's own capture,
// bound to the meeting's room conversation: a protocol 2 start with mode "meeting", the recording and the room as its
// target. The room is checked with the hub first: the target's session row says it is that recording's room (origin
// meeting, origin_ref the recording; the built-in read GET …/live, which no extension scope opens), and a room takes
// no other call (meeting_room): an ordinary call would bring search_knowledge and list_agents in front of the room. A
// room whose meeting is over refuses what is sent to it (409 meeting_ended): the call then ends as not_meeting_room.
//
// Everyone in the room may hear the fast layer, so it is told only the owner's name and the language (voice/meeting:
// never their notes), its only tool is delegate_task, which hands the question to the room, and its snapshot is the
// room's own last questions and answers, read from the room (never the app's recent, which may hold lines the room
// must not know). It says only what it handed over: the room's other turns (batches, heard asks, photos) are not
// followed, and the upstream never pauses (the meeting goes on for an hour, and a wake would cost the first words of
// the next Talk).
//
// The model hears only Talk: the app sends talk{on} and talk{off} around what the owner says to it, and between those
// spans the extension feeds the upstream silence itself, so the session stays open and the model hears nothing. The
// app is not trusted with that: its audio outside a span is dropped and logged, and the silence goes in its place, and
// a span it leaves open past talkMost is closed, so a phone bug cannot stream the meeting to the voice service.
//
// What it hands the room goes as the owner's words, so the user-speech gate (gate.go) always holds: only what the owner
// just said in Talk, or typed, opens it. A start's speech_gate (#5904) neither turns it off nor brings Send Anyway: a
// question the gate held back is not kept for a resend (the meeting page has no such button), and the owner says it
// again in the next Talk.

const (
	// modeMeeting is start.mode of a meeting call.
	modeMeeting = "meeting"
	// originMeeting is the origin of a meeting's room conversation (proto.Session.Origin, the manager's
	// assistant.OriginMeeting).
	originMeeting = "meeting"
	// roomTurns is how many of the room's last exchanges its snapshot is read from: most are batches of the meeting's
	// lines, which it leaves out, so it reads further back than an ordinary call's three.
	roomTurns = 12
	// meetingArtifactsMost bounds how many shared artifacts are included in the voice instructions / updates.
	meetingArtifactsMost = 8
	// meetingArtifactSnippetRunes bounds each shared artifact's text snippet in voice instructions / updates.
	meetingArtifactSnippetRunes = 240
	// meetingWakeNamesMost bounds how many wake names start.wake_names may pass.
	meetingWakeNamesMost = 8
	// meetingWakeNameMaxRunes drops overly long wake names instead of clipping them into unspeakable ellipses.
	meetingWakeNameMaxRunes = 32
	// meetingQuestionWindow bounds how far back a participant's last speech / typed ask counts as the end of the
	// question for latency telemetry.
	meetingQuestionWindow = 60 * time.Second
)

// meetingHoldingAfter is how long a continuous meeting call waits after delegate_task before speaking a short
// holding line via local TTS if the model has not spoken one and the room has not answered yet. Var for tests.
var meetingHoldingAfter = 2500 * time.Millisecond

// meetingHoldingDefer and meetingHoldingMaxDefer control deferring the holding line while a participant is still
// talking in the room (S2). Vars for tests.
var (
	meetingHoldingDefer    = 200 * time.Millisecond
	meetingHoldingMaxDefer = 5 * time.Second
)

// meetingTools are a push-to-talk meeting call's function tools: only the one that hands the question to the room.
var meetingTools = []string{"delegate_task"}

// meetingDuplexTools are a continuous online meeting call's function tools: room lookup and explicit silence.
var meetingDuplexTools = []string{"delegate_task", "remain_silent"}

// silenceTick is how often, and how much, silence the extension feeds the upstream between Talk spans.
var silenceTick = 100 * time.Millisecond

// talkMost is how long a Talk span stays open without the app's talk{off}: a little longer than the app's own
// longest (the Live Activity's talk window, 60 s). Past it the extension closes the span itself (capTalk), so a lost
// off (a gesture the system took over, a window whose timer never ran) cannot send the meeting to the voice service.
var talkMost = 90 * time.Second

// meetingCall is a meeting call's state beyond its target (under conversation.mu, except ctxMu which serializes
// mid-session context writes outside conversation.mu).
type meetingCall struct {
	recording       string
	continuous      bool                           // always-listening full-duplex online meeting (no Talk gate or silence feeder)
	wakeNames       []string                       // additional wake names from start.wake_names (e.g. bot display name)
	artifacts       []prompts.VoiceMeetingArtifact // shared documents/links captured in the meeting so far
	ctxMu           sync.Mutex                     // serializes mid-session meeting_context sends outside conversation.mu
	toldUp          upLink                         // upstream session that received toldArtifacts
	toldIn          prompts.VoiceInstructions      // base instructions snapshot used for toldUp (for instructionsUpdater rebuilds)
	toldTools       []string                       // tool list used for toldUp
	toldArtifacts   []prompts.VoiceMeetingArtifact // artifacts last sent to toldUp (start or update)
	questionEndAt   time.Time                      // last heard room voice / typed ask before the reply (latency telemetry)
	turnKind        string                         // "direct" | "holding" | "answer" for next non-holding speech turn
	turnLogged      bool                           // latency already logged for the current non-holding speech turn
	holdingLogged   bool                           // latency already logged for the current holding turn
	holdingTimer    *time.Timer                    // fires meetingHoldingAfter after accepted delegate_task if model stays silent
	holdingSeq      uint64                         // monotonic guard against stale holding timer callbacks
	holdingSpoke    bool                           // model or fallback already spoke (or gave up on) a holding line for the active lookup
	holdingGen      uint64                         // ttsBridge generation of an active local fallback holding turn (0 if none)
	holdingDeadline time.Time                      // latest time to wait for room silence before giving up on a holding line
	talk            bool                           // a Talk span is open (talk on, not yet off)
	talkAt          time.Time                      // it opened
	spans           int                            // Talk spans so far
	frames          int                            // the app's audio frames of the open span
	inside          int                            // the app's audio frames forwarded, in every span
	outside         int                            // the app's audio frames outside a span: dropped, the extension's silence went instead
	stray           bool                           // the frames outside a span now were logged (once a gap between spans)
	capped          int                            // spans the extension closed itself, open past talkMost
}

// checkRoom is nil when s, the target's session row (nil: not there), is recording's room; else the call's fatal
// error, not_meeting_room. The row says it (origin meeting, origin_ref the recording's id), as every hub this package
// runs on fills in: no other read, no fallback to the room's directory.
func (c *conversation) checkRoom(recording string, s *proto.Session) error {
	why := ""
	switch {
	case s == nil:
		why = "the target is not there"
	case s.Origin != originMeeting:
		why = "the target is not a meeting's room"
	case s.OriginRef != recording:
		why = "the target is another recording's room"
	default:
		return nil
	}
	c.logf("meeting %s: %s: not_meeting_room", recording, why)
	return &codedError{code: codeNotMeetingRoom, msg: i18n.T(c.language(), "voice-meeting.not_meeting_room")}
}

// isMeetingRoom: s is a meeting's room, as its row says (origin meeting).
func isMeetingRoom(s *proto.Session) bool {
	return s.Origin == originMeeting
}

// codeMeetingEnded is the hub's 409 code for a message sent to a room whose meeting is over.
const codeMeetingEnded = "meeting_ended"

// snapshotTurns is how many of the bound conversation's last exchanges its snapshot is read from.
func (c *conversation) snapshotTurns() int {
	if c.meeting != nil {
		return roomTurns
	}
	return 3
}

// recentFrom is the snapshot's last turns of the bound conversation, from its last exchanges (items).
func (c *conversation) recentFrom(items []proto.Item) []prompts.VoiceLine {
	if c.meeting != nil {
		return roomRecent(c.language(), items)
	}
	return recentOf(c.language(), items)
}

// roomRecent is a room's last questions and answers in items: the owner's own messages (no message source: not a
// batch, a heard ask, a photo or the meeting's header; nor a continuous call's question, said aloud by anyone in the
// meeting: prompts.IsMeetingRoomSpeech) and the room's replies to them, made speakable and cut. What
// the room wrote after any other message (a heard ask's answer, a batch or a photo it wrote about) goes with that
// message: kept, it would read as the answer to the owner's question before it. Tool calls (the topics) are left out.
func roomRecent(l i18n.Lang, items []proto.Item) []prompts.VoiceLine {
	var said []*proto.Item
	answering := false // the last user message was the owner's own: the room's text from here on answers it
	for i, it := range items {
		if it.Kind != proto.KindText {
			continue
		}
		switch it.Role {
		case "user":
			answering = it.Source == nil && it.Injected == nil && it.From == "" && !prompts.IsMeetingRoomSpeech(it.Text)
		case "assistant":
		default:
			continue
		}
		if !answering {
			continue // a reply whose question the window does not show is left out as well
		}
		said = append(said, &items[i])
	}
	// Making a text speakable is the costly part: done from the end, until one line more than is kept tells of a cut.
	var out []prompts.VoiceLine
	for i := len(said) - 1; i >= 0 && len(out) <= recentMost; i-- {
		if line := recentLine(l, said[i].Role, said[i].Text); line != nil {
			out = append(out, *line)
		}
	}
	slices.Reverse(out)
	if len(out) > recentMost {
		out = out[len(out)-recentMost:]
		for len(out) > 0 && out[0].Role != "user" {
			out = out[1:] // its question was cut
		}
	}
	return out
}

// meetingInstructions is what a meeting call's session is told (voice/meeting), from what any call's would be (in):
// the owner's and the assistant's names, the language, wake names, shared artifacts, the room's title and last turns,
// what this call said and waits for. Never in.Notes or in.ToneCard: the room hears it.
func meetingInstructions(in prompts.VoiceInstructions, tool, continuous bool, wakeNames []string, artifacts []prompts.VoiceMeetingArtifact) prompts.VoiceMeeting {
	m := prompts.VoiceMeeting{
		Lang:       in.Lang,
		Owner:      in.Owner,
		Assistant:  in.Assistant,
		WakeNames:  mergeWakeNames(wakeNames, in.Assistant),
		Tool:       tool,
		Artifacts:  artifacts,
		History:    in.History,
		Waiting:    in.Waiting,
		TTS:        in.TTS,
		Continuous: continuous,
	}
	if in.Target != nil {
		m.Title, m.Recent = in.Target.Title, in.Target.Recent
	}
	return m
}

// cleanWakeNames sanitizes, filters, deduplicates case-insensitively, and bounds wake names from start.wake_names:
// drops control/format characters (Cc/Cf, preserving U+200D ZWJ inside emoji sequences), drops names longer than
// meetingWakeNameMaxRunes instead of clipping them with an ellipsis, and drops names that contain no Unicode letter.
func cleanWakeNames(names []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(names))
	for _, raw := range names {
		s := sanitizeWakeName(raw)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
		if len(out) >= meetingWakeNamesMost {
			break
		}
	}
	return out
}

func sanitizeWakeName(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.Is(unicode.Cc, r):
			continue
		case unicode.Is(unicode.Cf, r) && r != '\u200d':
			continue
		default:
			b.WriteRune(r)
		}
	}
	s := oneLine(b.String())
	if s == "" || runeLen(s) > meetingWakeNameMaxRunes {
		return ""
	}
	hasLetter := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return ""
	}
	return s
}

// mergeWakeNames returns the deduplicated wake-name list for VoiceMeeting.WakeNames. Returns nil when
// start.wake_names was empty so callers that rely on the default Assistant name keep exact default rendering.
// Otherwise places the configured assistant name and "Persona" first so app-supplied names cannot crowd them out.
func mergeWakeNames(base []string, assistant string) []string {
	cleanedBase := cleanWakeNames(base)
	if len(cleanedBase) == 0 {
		return nil
	}
	merged := make([]string, 0, len(cleanedBase)+2)
	if a := strings.TrimSpace(assistant); a != "" {
		merged = append(merged, a)
	}
	merged = append(merged, "Persona")
	merged = append(merged, cleanedBase...)
	return cleanWakeNames(merged)
}

func normalizeMeetingArtifactKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "doc", "link", "image", "file":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "doc"
	}
}

// sanitizeMeetingArtifacts normalizes, clips, and bounds shared artifacts for the voice layer, preserving
// active on-screen shares first and then the most recent items up to meetingArtifactsMost.
func sanitizeMeetingArtifacts(in []prompts.VoiceMeetingArtifact) []prompts.VoiceMeetingArtifact {
	var active, rest []prompts.VoiceMeetingArtifact
	for _, a := range in {
		kind := normalizeMeetingArtifactKind(a.Kind)
		title := clipRunes(oneLine(a.Title), 120)
		if title == "" {
			continue
		}
		item := prompts.VoiceMeetingArtifact{
			N:       a.N,
			Kind:    kind,
			Source:  strings.TrimSpace(a.Source),
			Title:   title,
			Sharer:  clipRunes(oneLine(a.Sharer), 64),
			Active:  a.Active,
			Snippet: clipRunes(oneLine(a.Snippet), meetingArtifactSnippetRunes),
		}
		if item.Active {
			active = append(active, item)
		} else {
			rest = append(rest, item)
		}
	}
	if len(active) > meetingArtifactsMost {
		active = active[len(active)-meetingArtifactsMost:]
	}
	room := meetingArtifactsMost - len(active)
	if room > 0 && len(rest) > room {
		rest = rest[len(rest)-room:]
	}
	if room <= 0 {
		rest = nil
	}
	return append(active, rest...)
}

// diffMeetingArtifacts returns only artifacts in cur that were not identically present in prev.
func diffMeetingArtifacts(prev, cur []prompts.VoiceMeetingArtifact) []prompts.VoiceMeetingArtifact {
	if len(prev) == 0 {
		return slices.Clone(cur)
	}
	var out []prompts.VoiceMeetingArtifact
	for _, a := range cur {
		if !slices.Contains(prev, a) {
			out = append(out, a)
		}
	}
	return out
}

// fitMeeting renders in, trimming the oldest history lines (and then artifact snippets / oldest artifacts) as
// needed to stay within instructionsMost (fitInstructions).
func fitMeeting(in prompts.VoiceMeeting) string {
	s := prompts.RenderVoiceMeeting(in)
	for runeLen(s) > instructionsMost && len(in.History) > 0 {
		in.History = in.History[1:]
		s = prompts.RenderVoiceMeeting(in)
	}
	if runeLen(s) > instructionsMost && len(in.Artifacts) > 0 {
		arts := slices.Clone(in.Artifacts)
		for i := range arts {
			arts[i].Snippet = ""
		}
		in.Artifacts = arts
		s = prompts.RenderVoiceMeeting(in)
		for runeLen(s) > instructionsMost && len(in.Artifacts) > 0 {
			in.Artifacts = in.Artifacts[1:]
			s = prompts.RenderVoiceMeeting(in)
		}
	}
	return s
}

// meetingContextToldAt records the base instructions inputs and artifacts that upstream session up started with
// so mid-session meeting_context updates can replace instructions cleanly (instructionsUpdater) or send only
// incremental diffs (quietContextWire), and skip no-op pushes after ready.
func (c *conversation) meetingContextToldAt(up upLink, in prompts.VoiceInstructions, tools []string, arts []prompts.VoiceMeetingArtifact) {
	c.mu.Lock()
	if m := c.meeting; m != nil {
		m.toldUp = up
		m.toldIn = in
		m.toldTools = slices.Clone(tools)
		m.toldArtifacts = slices.Clone(arts)
	}
	c.mu.Unlock()
}

// meetingContextFrame updates a continuous meeting call's known shared artifacts and schedules a serialized
// mid-session update on dialects that support guaranteed-silent updates (instructionsUpdater or quietContextWire).
// Dialects without guaranteed-silent mid-session updates (codexWire, liveWire, volcWire) store the artifacts for reconnect.
func (c *conversation) meetingContextFrame(arts []prompts.VoiceMeetingArtifact) {
	cleaned := sanitizeMeetingArtifacts(arts)
	c.mu.Lock()
	m := c.meeting
	if c.closed || m == nil || !m.continuous {
		c.mu.Unlock()
		return
	}
	if slices.Equal(m.artifacts, cleaned) {
		c.mu.Unlock()
		return
	}
	m.artifacts = cleaned
	c.meetingContextTellLocked()
	c.mu.Unlock()

	c.logf("meeting context updated: %d shared artifact(s)", len(cleaned))
}

// meetingContextTellLocked launches a serialized context update if the current ready upstream session has not yet
// seen the latest m.artifacts (mu held).
func (c *conversation) meetingContextTellLocked() {
	m := c.meeting
	if c.closed || !c.ready || c.up == nil || c.w == nil || m == nil || !m.continuous || m.toldUp != c.up {
		return
	}
	if slices.Equal(m.toldArtifacts, m.artifacts) {
		return
	}
	_, hasUpd := c.w.(instructionsUpdater)
	_, hasQuiet := c.w.(quietContextWire)
	if !hasUpd && !hasQuiet {
		return
	}
	go c.meetingContextTell(c.up)
}

// meetingContextTell serializes mid-session meeting_context writes on m.ctxMu, re-reading m.artifacts under c.mu
// right before writing so rapid updates never land out of order or interleave.
func (c *conversation) meetingContextTell(up upLink) {
	m := c.meeting
	if m == nil {
		return
	}
	m.ctxMu.Lock()
	defer m.ctxMu.Unlock()

	c.mu.Lock()
	if c.closed || !c.ready || c.up != up || m.toldUp != up || slices.Equal(m.toldArtifacts, m.artifacts) {
		c.mu.Unlock()
		return
	}
	w := c.w
	lang := string(c.language())
	prev := slices.Clone(m.toldArtifacts)
	cur := slices.Clone(m.artifacts)
	m.toldIn.Waiting = c.waiting()
	m.toldIn.History = nil
	toldIn := m.toldIn
	toldIn.Waiting = slices.Clone(m.toldIn.Waiting)
	toldTools := slices.Clone(m.toldTools)
	continuous := m.continuous
	wakeNames := slices.Clone(m.wakeNames)
	m.toldArtifacts = cur
	c.mu.Unlock()

	if u, ok := w.(instructionsUpdater); ok {
		text := fitMeeting(meetingInstructions(toldIn, len(toldTools) > 0, continuous, wakeNames, cur))
		_ = c.writeUp(up, u.newInstructions(text))
		return
	}
	if qw, ok := w.(quietContextWire); ok {
		diff := diffMeetingArtifacts(prev, cur)
		if len(diff) == 0 {
			return
		}
		text := prompts.RenderVoiceMeetingContext(prompts.VoiceMeetingContext{
			Lang:      lang,
			Artifacts: diff,
		})
		for _, frame := range qw.quietContext(text) {
			if c.writeUp(up, frame) != nil {
				return
			}
		}
	}
}

// meetingQuestionEndLocked returns the timestamp of the last heard room voice or typed ask before the reply (mu held).
func (c *conversation) meetingQuestionEndLocked(now time.Time) time.Time {
	if end := latest(c.pace.voice, c.gate.typed); !end.IsZero() && now.Sub(end) <= meetingQuestionWindow {
		return end
	}
	if !c.gate.caption.IsZero() && now.Sub(c.gate.caption) <= meetingQuestionWindow {
		return c.gate.caption
	}
	return now
}

// noteMeetingReplyStartLocked anchors latency tracking when an upstream reply begins on a continuous meeting call
// (mu held). If a room answer or delegation refusal was just delivered for a pending question, preserve its
// questionEndAt and kind.
func (c *conversation) noteMeetingReplyStartLocked(now time.Time) {
	m := c.meeting
	if m == nil || !m.continuous {
		return
	}
	if (m.turnKind == "answer" || m.turnKind == "refusal") && !m.turnLogged {
		return
	}
	m.questionEndAt = c.meetingQuestionEndLocked(now)
	m.turnKind = "direct"
	m.turnLogged = false
}

// noteMeetingDelegationLocked records the question-end anchor for a continuous meeting delegation before the
// user-speech gate decides (mu held). It does NOT arm the holding timer yet; armMeetingHoldingLocked runs only
// after the gate accepts the delegation.
func (c *conversation) noteMeetingDelegationLocked(now time.Time) {
	m := c.meeting
	if m == nil || !m.continuous {
		return
	}
	if m.questionEndAt.IsZero() || m.turnKind == "answer" || m.turnKind == "refusal" || now.Sub(m.questionEndAt) > meetingQuestionWindow {
		m.questionEndAt = c.meetingQuestionEndLocked(now)
	}
	c.cancelMeetingHoldingLocked()
	m.holdingDeadline = time.Time{}
	m.holdingSpoke = false
	m.holdingLogged = false
}

// armMeetingHoldingLocked schedules a short holding line after an accepted delegate_task on a continuous meeting
// call if the model has not already spoken one in this turn (mu held). Remaining delay is measured from acted so
// any gate wait is accounted for.
func (c *conversation) armMeetingHoldingLocked(acted, now time.Time) {
	m := c.meeting
	if m == nil || !m.continuous {
		return
	}
	c.cancelMeetingHoldingLocked()
	if c.replyVoiced || c.ttsReplyHadTurn || c.ttsCurGen != 0 {
		m.holdingSpoke = true
		return
	}
	m.holdingSpoke = false
	after := meetingHoldingAfter
	if after <= 0 {
		return
	}
	delay := max(after-now.Sub(acted), 0)
	m.holdingDeadline = acted.Add(after + meetingHoldingMaxDefer)
	seq := m.holdingSeq
	m.holdingTimer = time.AfterFunc(delay, func() {
		c.fireMeetingHolding(seq)
	})
}

// cancelMeetingHoldingLocked stops any armed meeting holding-line timer and invalidates in-flight callbacks (mu held).
func (c *conversation) cancelMeetingHoldingLocked() {
	m := c.meeting
	if m == nil {
		return
	}
	if m.holdingTimer != nil {
		m.holdingTimer.Stop()
		m.holdingTimer = nil
	}
	m.holdingSeq++
}

// cancelUnvoicedHoldingTurnLocked aborts a queued or synthesizing local holding TTS turn if it has not yet voiced
// any audio frame to the room, freeing the TTS bridge immediately for an early room answer (mu held).
func (c *conversation) cancelUnvoicedHoldingTurnLocked() {
	m := c.meeting
	if m == nil || m.holdingGen == 0 || c.tts == nil {
		return
	}
	t := c.ttsTurnLocked(m.holdingGen)
	if t == nil || t.voiced {
		return
	}
	gen := t.gen
	m.holdingGen = 0
	c.popTTSTurnLocked(gen)
	if t.cancelCh != nil {
		close(t.cancelCh)
	}
	c.tts.CancelTurn(gen)
	if t.opened {
		c.closeReply(true)
	}
}

// fireMeetingHolding speaks one short localized holding line via the call's TTS bridge if the lookup is still
// waiting, neither the model nor a fallback has spoken yet, and no participant is currently speaking.
func (c *conversation) fireMeetingHolding(seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.meeting
	if c.closed || m == nil || !m.continuous || m.holdingSeq != seq || m.holdingSpoke {
		return
	}
	m.holdingTimer = nil
	if c.replyVoiced || c.ttsReplyHadTurn || c.ttsCurGen != 0 || (c.tts != nil && c.tts.Active()) {
		m.holdingSpoke = true
		return
	}
	now := time.Now()
	if c.user != nil || (!c.pace.voice.IsZero() && now.Sub(c.pace.voice) < captionQuiet) {
		if !m.holdingDeadline.IsZero() && !now.Before(m.holdingDeadline) {
			m.holdingSpoke = true
			return
		}
		wait := meetingHoldingDefer
		if wait <= 0 {
			wait = 50 * time.Millisecond
		}
		if c.user == nil && !c.pace.voice.IsZero() {
			if rem := captionQuiet - now.Sub(c.pace.voice); rem > 0 && rem < wait {
				wait = rem + 10*time.Millisecond
			}
		}
		m.holdingTimer = time.AfterFunc(wait, func() {
			c.fireMeetingHolding(seq)
		})
		return
	}
	m.holdingSpoke = true
	if c.tts == nil {
		return
	}
	line := i18n.T(c.language(), "voice-meeting.holding_line")
	if strings.TrimSpace(line) == "" {
		return
	}
	gen := c.tts.EnqueueTurn(c.voice)
	if gen == 0 {
		return
	}
	m.holdingGen = gen
	m.holdingLogged = false
	c.ttsLastGen = gen
	c.ttsTurns = append(c.ttsTurns, &ttsCallTurn{
		gen:         gen,
		startedAt:   now,
		holding:     true,
		holdingText: line,
		cancelCh:    make(chan struct{}),
	})
	c.tts.Feed(gen, line)
	c.tts.EndText(gen)
}

// noteMeetingAnswerDeliveredLocked cancels any pending holding timer or unvoiced local holding turn when a
// delegated room answer arrives, and marks the next non-holding spoken reply as "answer" for latency telemetry
// (mu held).
func (c *conversation) noteMeetingAnswerDeliveredLocked(now time.Time) {
	c.noteMeetingOutcomeDeliveredLocked(now, "answer")
}

// noteMeetingRefusalDeliveredLocked cancels any pending holding timer or unvoiced local holding turn when a
// delegation is refused or fails without a room answer, and marks the next non-holding spoken reply as "refusal"
// so refusals are never logged as kind=answer (mu held).
func (c *conversation) noteMeetingRefusalDeliveredLocked(now time.Time) {
	c.noteMeetingOutcomeDeliveredLocked(now, "refusal")
}

func (c *conversation) noteMeetingOutcomeDeliveredLocked(now time.Time, kind string) {
	m := c.meeting
	if m == nil || !m.continuous {
		return
	}
	c.cancelMeetingHoldingLocked()
	c.cancelUnvoicedHoldingTurnLocked()
	if m.questionEndAt.IsZero() {
		m.questionEndAt = now
	}
	m.turnKind = kind
	m.turnLogged = false
}

// logMeetingLatencyLocked records last_voice_to_speech_start_ms once per spoken turn in a continuous meeting
// (numbers and kind only, never speech text; mu held). Holding turns (local fallback or model-spoken holding
// phrases) log kind=holding without consuming the subsequent room answer's kind=answer log.
func (c *conversation) logMeetingLatencyLocked(now time.Time, holding bool) {
	m := c.meeting
	if m == nil || !m.continuous || m.questionEndAt.IsZero() {
		return
	}
	if holding {
		if m.holdingLogged {
			return
		}
		m.holdingLogged = true
		c.logf("meeting latency: kind=holding last_voice_to_speech_start_ms=%d", durMS(now.Sub(m.questionEndAt)))
		return
	}
	if m.holdingTimer != nil {
		c.cancelMeetingHoldingLocked()
		m.holdingSpoke = true
		if m.turnKind == "direct" {
			m.turnKind = "holding"
		}
	}
	if m.turnKind == "holding" {
		if m.holdingLogged {
			return
		}
		m.holdingLogged = true
		c.logf("meeting latency: kind=holding last_voice_to_speech_start_ms=%d", durMS(now.Sub(m.questionEndAt)))
		return
	}
	if m.turnLogged {
		return
	}
	m.turnLogged = true
	kind := m.turnKind
	if kind == "" {
		kind = "direct"
	}
	c.logf("meeting latency: kind=%s last_voice_to_speech_start_ms=%d", kind, durMS(now.Sub(m.questionEndAt)))
}

// talkFrame takes the app's talk frame: a Talk span opens (on) or closes. A call that is not a meeting call ignores it
// (logged once): its audio is the user speaking to it all along.
func (c *conversation) talkFrame(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.meeting
	if m == nil {
		if !c.talkIgnored {
			c.talkIgnored = true
			c.logf("talk frames on a call that is not a meeting call: ignored")
		}
		return
	}
	now := time.Now()
	c.capTalk(now)
	if on == m.talk {
		return // said again, or the off of a span closed past talkMost
	}
	if on {
		m.talk, m.talkAt, m.frames, m.stray = true, now, 0, false
		m.spans++
		c.logf("talk %d: on", m.spans)
		return
	}
	m.talk = false
	c.logf("talk %d: off after %v, %d frames of audio", m.spans, logDur(now.Sub(m.talkAt)), m.frames)
}

// talkGate says whether a frame of the app's audio, n bytes long, goes to the upstream (mu held): always on an ordinary
// call; on a meeting call only inside a Talk span. Outside one it is dropped (the extension's silence goes instead,
// feedSilence) and logged, once a gap.
func (c *conversation) talkGate(n int) bool {
	m := c.meeting
	if m == nil || m.continuous {
		return true
	}
	c.capTalk(time.Now())
	switch {
	case m.talk:
		m.frames++
		m.inside++
		return true
	}
	m.outside++
	if !m.stray {
		m.stray = true
		c.logf("the app sent audio outside a Talk span (%d bytes): dropped, the upstream hears silence", n)
	}
	return false
}

// capTalk closes a meeting call's Talk span that has been open longer than talkMost at now (mu held): from then on
// the upstream hears the extension's silence and the app's audio is dropped, until the next talk{on}.
func (c *conversation) capTalk(now time.Time) {
	m := c.meeting
	if m == nil || !m.talk || now.Sub(m.talkAt) <= talkMost {
		return
	}
	m.talk, m.stray = false, false
	m.capped++
	c.logf("talk %d: no talk off after %v, %d frames of audio: closed, the upstream hears silence until the next talk on",
		m.spans, logDur(now.Sub(m.talkAt)), m.frames)
}

// feedSilence feeds a meeting call's upstream silence, tick by tick, while no Talk span is open and a session is up,
// until the call ends.
func (c *conversation) feedSilence(tick time.Duration) {
	t := time.NewTicker(tick)
	defer t.Stop()
	var zeros []byte
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		c.capTalk(time.Now()) // a span whose off never came: closed even while the app sends nothing
		up, w, ready, open, rate := c.up, c.w, c.ready, c.meeting.talk, 0
		if c.p != nil {
			rate = c.p.inputRate()
		}
		c.mu.Unlock()
		if !ready || up == nil || open || rate <= 0 {
			continue
		}
		if n := int(int64(rate)*int64(tick)/int64(time.Second)) * 2; len(zeros) != n { // PCM16, mono
			zeros = make([]byte, n)
		}
		_ = c.writeUp(up, w.audio(zeros)) // a stuck session: its reader sees the close and lost runs
	}
}

// meetingLog is what the call's last line says of a meeting call ("" for another).
func (m *meetingCall) meetingLog() string {
	if m == nil {
		return ""
	}
	capped := ""
	if m.capped > 0 {
		capped = fmt.Sprintf(" (%d closed past %v)", m.capped, logDur(talkMost))
	}
	return fmt.Sprintf(", talk spans %d%s, audio frames %d (outside a span %d)", m.spans, capped, m.inside, m.outside)
}
