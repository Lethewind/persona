package meetingroom

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// Lean context assembly reuses livealgo's pure room-span/compaction/list
// rules and adds the prompt-facing context lines the room receives.

// LeanState is the pure snapshot the lean rules read.
type leanState struct {
	Segments       []livealgo.Segment
	Fed            int
	SpanAt         int
	ListsDue       bool
	ListsAt        time.Time
	CompactStarted bool
	Now            time.Time
}

// LeanState is the exported alias.
type LeanState = leanState

// CompactDue reports whether the batches since spanAt cover both the
// RoomCompactSpan (45m) and RoomCompactRunes (10000) thresholds.
func CompactDue(st LeanState) bool {
	return livealgo.RoomCompactDue(st.Segments, st.Fed, st.SpanAt)
}

// ListsDue reports whether the next lean batch shows topics/highlights.
func ListsDue(st LeanState) bool {
	return livealgo.RoomListsDue(st.ListsDue, st.ListsAt, st.Now)
}

// LeanContext builds the compacted room context text from the latest lines and
// topics/highlights. The lines are rendered through livealgo.MeetingLinesText
// with the supplied wall-clock formatter; the caller owns the zone clock.
func LeanContext(st LeanState, from, to *float64, clockAt func(sec float64) string) string {
	lines := livealgo.MeetingLinesText(st.Segments, from, to, clockAt)
	return lines
}

// RoomHeader builds the first room message view from a meeting projection.
// feedMeetingName precedence is title -> calendar title -> start label; the
// caller supplies the resolved name and formatted start.
func BuildRoomHeader(title, calendarTitle, location, language, started string, attendees []string, role string) string {
	cal := oneLine(calendarTitle)
	loc := oneLine(location)
	people := make([]string, 0, len(attendees))
	for _, a := range attendees {
		if a = oneLine(a); a != "" {
			people = append(people, a)
		}
	}
	return RenderRoomHeader(RoomHeaderView{
		Title:     title,
		Calendar:  cal,
		Location:  loc,
		Attendees: people,
		Started:   started,
		Language:  language,
		Role:      role,
	})
}

// FeedMeetingName resolves the meeting display name with the legacy precedence
// and a 100-rune cap (feedTitleRunes).
func FeedMeetingName(title, calendarTitle, startLabel string) string {
	name := oneLine(title)
	if name == "" {
		name = oneLine(calendarTitle)
	}
	if name == "" {
		name = oneLine(startLabel)
	}
	return cutRunes(name, 100)
}

// HeardQuestion builds the heard/caption question text from the lines in the
// HeardSeconds window and the tap time. It returns the rendered room-heard
// context plus the joined raw question.
func HeardQuestion(segs []livealgo.Segment, at float64, clockAt func(sec float64) string) (raw string, contextText string) {
	heard := livealgo.HeardLines(segs, at)
	if len(heard) == 0 {
		return "", ""
	}
	parts := make([]string, 0, len(heard))
	for _, sg := range heard {
		parts = append(parts, oneLine(sg.Text))
	}
	raw = strings.Join(parts, " ")
	contextText = livealgo.MeetingLinesText(heard, nil, nil, clockAt)
	return raw, contextText
}

// AnswerText applies the room answer normalization: markdown stripped then
// plain-answer sentence cut at 400 runes.
func AnswerText(reply string) string {
	return livealgo.PlainAnswer(livealgo.StripMarkdown(reply))
}

// AnswerSources validates model-named sources against the material earlier
// meetings and projects, deduped in model order and capped by the pure rule.
func AnswerSources(earlier []livealgo.EarlierMeeting, named []json.RawMessage) []AskSource {
	got := livealgo.AnswerSources(earlier, named)
	out := make([]AskSource, 0, len(got))
	for _, s := range got {
		out = append(out, AskSource{Kind: AskSourceKind(s.Kind), ID: string(s.ID), Name: s.Name})
	}
	return out
}
