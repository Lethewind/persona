package recording

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The meeting tools a room conversation has (docs/assistant/meeting-minutes.md "Meeting tools"), served by the hub and
// each bound to the room's own recording: they take no recording id. The room is listed and may call these only;
// every other tool call is refused (guestRefuses).

// meetingRoomToolNames are the meeting-scoped tools a room owns (served directly by the recording module):
// phase 1's, meeting_photo_note (phase 3), meeting_topics_set (phase 2), meeting_highlights_set (phase 2b),
// meeting_artifacts, and meeting_read_doc. A room started before a tool was added keeps the list it started
// with (the guest book's, the node's allowed tools).
func meetingRoomToolNames() []string {
	return []string{"meeting_lines", "meeting_earlier", "meeting_photo_note", toolTopicsSet, toolHighlightsSet, toolMeetingArtifacts, toolMeetingReadDoc}
}

// meetingRoomLegacyMaxTools is the pre-expansion node guest tool limit (node/assistant_guest.go maxGuestTools).
const meetingRoomLegacyMaxTools = 8

// meetingRoomStartToolNames chooses the tool allowlist for a new meeting room based on maxTools advertised
// by the node's assistant.guest_prepare (0 on older nodes still capped at 8 tools) and the authoritative
// workTools list provided by the assistant host.
func meetingRoomStartToolNames(maxTools int, workTools []recordingwire.RoomWorkTool) []string {
	if maxTools <= 0 {
		// Older node enforcing maxGuestTools=8: keep the core meeting tools plus legacy-flagged work tools
		// from the host list so rolling upgrades never fail guest tool validation.
		out := []string{"meeting_lines", "meeting_earlier", "meeting_photo_note", toolTopicsSet, toolHighlightsSet, toolMeetingArtifacts}
		for _, wt := range workTools {
			if wt.Legacy && len(out) < meetingRoomLegacyMaxTools {
				out = append(out, wt.Name)
			}
		}
		return out
	}
	full := meetingRoomToolNames()
	writeSet := make(map[string]bool, len(workTools))
	for _, wt := range workTools {
		full = append(full, wt.Name)
		if wt.Write {
			writeSet[wt.Name] = true
		}
	}
	if len(full) <= maxTools {
		return full
	}
	// Drop write tools first before trimming read-only tools.
	trimmed := make([]string, 0, len(full))
	for _, name := range full {
		if writeSet[name] {
			continue
		}
		trimmed = append(trimmed, name)
	}
	if len(trimmed) > maxTools {
		return trimmed[:maxTools]
	}
	return trimmed
}

// toolTopicsSet is the room's tool that replaces its meeting's topics (docs/assistant/meeting-minutes.md "Phase 2:
// live view"); a room's batches show the topics only to a room that has it (roomFeed).
const toolTopicsSet = "meeting_topics_set"

// toolHighlightsSet is the room's tool that replaces its meeting's highlights (docs/assistant/meeting-minutes.md
// "Phase 2b: highlights"); a room's batches show the highlights only to a room that has it (roomFeed).
const toolHighlightsSet = "meeting_highlights_set"

// meetingRoomTools are a room's tools as its MCP server lists them.
func meetingRoomTools() []proto.Tool {
	var out []proto.Tool
	for _, name := range meetingRoomToolNames() {
		t := prompts.Tool(name)
		out = append(out, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

// meetingLinesRunes is how much meeting_lines gives at most, the newest kept. The limit has one home in livealgo.
const meetingLinesRunes = livealgo.MeetingLinesRunes

// roomToolCall runs a room's call of tool name for recording.
func (s *Recordings) roomToolCall(ctx context.Context, recording, name string, args json.RawMessage) proto.ToolResult {
	e, err := s.kbGet(ctx)
	if err != nil {
		return proto.TextResult("the meeting's material is not available now", true)
	}
	switch name {
	case "meeting_lines":
		var a struct {
			From *float64 `json:"from"`
			To   *float64 `json:"to"`
		}
		if len(args) > 0 && json.Unmarshal(args, &a) != nil {
			return proto.TextResult("from and to are seconds from the meeting's start", true)
		}
		l, rec, err := writersOf(e).LiveRead(recording)
		if err != nil {
			return proto.TextResult("this meeting's lines are not available", true)
		}
		return proto.TextResult(meetingLinesText(rec, l.Segments, a.From, a.To, s.location(ctx)), false)
	case "meeting_earlier":
		var a struct {
			Query string `json:"query"`
		}
		if json.Unmarshal(args, &a) != nil {
			return proto.TextResult("query is required", true)
		}
		earlier, err := writersOf(e).EarlierMaterial(recording, a.Query)
		if err != nil {
			return proto.TextResult("earlier meetings are not available", true)
		}
		var srcs []recordingwire.AskSource
		for _, em := range earlier {
			srcs = append(srcs, recordingwire.AskSource{Kind: recordingwire.KindRecording, ID: em.ID, Name: em.Name, When: em.When})
			for _, p := range em.Projects {
				srcs = append(srcs, recordingwire.AskSource{Kind: recordingwire.KindProject, ID: p.Slug, Name: p.Name})
			}
		}
		s.room.noteSources(recording, srcs)
		in := s.answerInput(ctx, recordingwire.MeetingMaterial{EarlierAvailable: true, Earlier: earlier}, recordingwire.LiveAsk{QuestionSource: askTyped}, nil)
		out, err := json.Marshal(map[string]any{"earlier_meetings": in.Earlier})
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(string(out), false)
	case "meeting_photo_note":
		return photoNoteTool(writersOf(e), recording, args) // meeting_photos.go
	case toolTopicsSet:
		return topicsSetTool(writersOf(e), recording, args, s.attendNow())
	case toolHighlightsSet:
		return highlightsSetTool(writersOf(e), recording, args, s.location(ctx), s.attendNow())
	case toolMeetingArtifacts:
		return artifactsTool(writersOf(e), recording, args, string(s.lang(ctx))) // meeting_artifacts.go
	case toolMeetingReadDoc:
		return s.readDocTool(ctx, writersOf(e), e.FilterMeetingDocument, recording, args) // meeting_artifacts.go
	}
	return proto.TextResult("unknown tool "+name, true)
}

// meetingLinesText is recording r's live lines said between from and to (seconds; nil: open) as "[m:ss · HH:MM]
// text", the offset from the start and then the clock time a batch gives the line in loc (writers.LiveClock, what a
// highlight's said_at copies), at most meetingLinesRunes, the newest kept. The selection and rendering rule is
// livealgo.MeetingLinesText; the wall-clock callback stays here so the host's writers.LiveClock is reused.
func meetingLinesText(r recordingwire.Recording, segs []recordingwire.LiveSegment, from, to *float64, loc *time.Location) string {
	return livealgo.MeetingLinesText(toLiveSegments(segs), from, to, func(sec float64) string {
		return writers.LiveClock(r, sec, loc)
	})
}

// roomState is what the manager holds in memory for the rooms: the asks waiting for a room to come up (woken when it
// is ready, unavailable or ended), one ask at a time per room (a photo's send takes the slot too), the earlier meetings
// meeting_earlier gave during the ask being answered (its sources), and the failed sends of photo messages.
type roomState struct {
	mu         sync.Mutex
	waiters    map[string][]chan struct{}           // by recording: asks waiting for its room
	turn       map[string]chan struct{}             // by recording: held while an ask runs in its room
	sources    map[string][]recordingwire.AskSource // by recording: what meeting_earlier gave since the running ask was sent
	photoTries map[string]int                       // by client_msg_id: failed sends of a photo's message (meeting_photos.go)
}

// wait is a channel closed when recording's room changes (wake), and a cleanup that removes it when no longer waited on.
func (r *roomState) wait(recording string) (<-chan struct{}, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiters == nil {
		r.waiters = map[string][]chan struct{}{}
	}
	ch := make(chan struct{})
	r.waiters[recording] = append(r.waiters[recording], ch)
	return ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		list := r.waiters[recording]
		i := slices.Index(list, ch)
		if i < 0 {
			return
		}
		list = slices.Delete(list, i, i+1)
		if len(list) == 0 {
			delete(r.waiters, recording)
		} else {
			r.waiters[recording] = list
		}
	}
}

// wake: recording's room changed (ready, unavailable, ended).
func (r *roomState) wake(recording string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ch := range r.waiters[recording] {
		close(ch)
	}
	delete(r.waiters, recording)
}

// take holds recording's room for one ask: false while another one runs there (done is closed when it ends).
func (r *roomState) take(recording string) (release func(), done <-chan struct{}, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn == nil {
		r.turn = map[string]chan struct{}{}
	}
	if ch := r.turn[recording]; ch != nil {
		return nil, ch, false
	}
	ch := make(chan struct{})
	r.turn[recording] = ch
	if r.sources == nil {
		r.sources = map[string][]recordingwire.AskSource{}
	}
	delete(r.sources, recording)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.turn[recording] == ch {
			delete(r.turn, recording)
			close(ch)
		}
	}, nil, true
}

// noteSources keeps what meeting_earlier gave in recording's room while an ask runs there.
func (r *roomState) noteSources(recording string, srcs []recordingwire.AskSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn[recording] == nil {
		return
	}
	if r.sources == nil {
		r.sources = map[string][]recordingwire.AskSource{}
	}
	r.sources[recording] = append(r.sources[recording], srcs...)
}

// takeSources are the sources of the ask that ran in recording's room: each once, at most 6.
func (r *roomState) takeSources(recording string) []recordingwire.AskSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []recordingwire.AskSource{}
	for _, src := range r.sources[recording] {
		if len(out) >= 6 {
			break
		}
		if !slices.ContainsFunc(out, func(x recordingwire.AskSource) bool { return x.Kind == src.Kind && x.ID == src.ID }) {
			out = append(out, src)
		}
	}
	delete(r.sources, recording)
	return out
}

// topicsSetTool is the room's meeting_topics_set {topics} for recording, its own meeting: the whole list replaces the
// topics at now. A list that breaks a limit is refused saying which (writers.CleanTopics), and nothing changes.
func topicsSetTool(w *writers.Writers, recording string, args json.RawMessage, now time.Time) proto.ToolResult {
	var a struct {
		Topics *[]recordingwire.LiveTopic `json:"topics"`
	}
	if json.Unmarshal(args, &a) != nil || a.Topics == nil {
		return proto.TextResult("topics is required, and is the whole list of the meeting's topics: each {title, state, at?, note?}, "+
			"title and note text, state done, current or open, at a number of seconds from the meeting's start", true)
	}
	changed, err := w.TopicsSet(recording, *a.Topics, now)
	switch {
	case err == nil && changed:
		return proto.TextResult("Topics saved.", false)
	case err == nil:
		return proto.TextResult("The topics are as they were: nothing changed.", false)
	case errors.Is(err, recordingwire.ErrBadTopics):
		return proto.TextResult(err.Error()+". Nothing was saved: send the whole list again within the limits.", true)
	case errors.Is(err, kbwire.ErrReadOnly):
		return proto.TextResult("the meeting's topics can't be changed now", true)
	}
	return proto.TextResult("this meeting's topics are not available now", true)
}

// highlightsSetTool is the room's meeting_highlights_set {highlights} for recording, its own meeting: the whole list of
// {text, said_at} replaces the highlights at now, each said_at resolved in loc, the zone the batches are written in
// (writers.HighlightsSet). A list that is not one, or breaks a limit, is refused saying which, and nothing changes.
func highlightsSetTool(w *writers.Writers, recording string, args json.RawMessage, loc *time.Location, now time.Time) proto.ToolResult {
	var a struct {
		Highlights *[]json.RawMessage `json:"highlights"` // nil when absent or null
	}
	if json.Unmarshal(args, &a) != nil || a.Highlights == nil {
		return proto.TextResult("highlights is required, and is the whole list of the meeting's highlights: each {text, said_at}, "+
			"text one short sentence, said_at the HH:MM of the batch line it was made in", true)
	}
	said := make([]recordingwire.HighlightSaid, len(*a.Highlights))
	for i, raw := range *a.Highlights {
		var h struct {
			Text   *string `json:"text"`
			SaidAt *string `json:"said_at"`
		}
		if json.Unmarshal(raw, &h) != nil || h.Text == nil || h.SaidAt == nil { // null, not an object, not strings
			said[i].Malformed = true // refused in its place, after the count (writers.CleanHighlights)
			continue
		}
		said[i] = recordingwire.HighlightSaid{Text: *h.Text, SaidAt: *h.SaidAt}
	}
	changed, err := w.HighlightsSet(recording, said, loc, now)
	switch {
	case err == nil && changed:
		return proto.TextResult("Highlights saved.", false)
	case err == nil:
		return proto.TextResult("The highlights are as they were: nothing changed.", false)
	case errors.Is(err, recordingwire.ErrBadHighlights):
		return proto.TextResult(err.Error()+". Nothing was saved: send the whole list again within the limits.", true)
	case errors.Is(err, kbwire.ErrReadOnly):
		return proto.TextResult("the meeting's highlights can't be changed now", true)
	}
	return proto.TextResult("this meeting's highlights are not available now", true)
}
