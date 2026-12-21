package writers

import (
	"cmp"
	"slices"
	"sort"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// What the answering model of an attended meeting reads (docs/assistant/meeting-minutes.md "What the hub gives the
// answering model"): an answer may be said aloud in front of other people, who can ask for anything it was given, so
// the boundary is this material, not the prompt. Until #3862 phase 1 adds a private-meeting mark, only this meeting's
// own material is included. EarlierMeetingsInAnswers gates the other three sources below together, and with it only
// meetings marked not private are material ("The private mark", meeting.go).
// The four possible sources are this meeting's own
// upload title and calendar hint, live sentences, answered questions and its photos' words (caption, recognized text,
// the room's note; never an image); the minutes of earlier meetings (never their
// transcript, summary, live log or questions); the name and status of the projects those meetings are linked to; and
// the to-do ids of their action items, whose open or done the assistant looks up. Nothing else of the knowledge base
// (chats, people, documents, notes, project goals, summaries or timelines, pinned facts) is read here.

// MeetingMaterial is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type MeetingMaterial = recordingwire.MeetingMaterial

// EarlierMeeting is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type EarlierMeeting = recordingwire.EarlierMeeting

// EarlierProject is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type EarlierProject = recordingwire.EarlierProject

// EarlierMaterial is the earlier meetings for a question asked during recording id's meeting (the room's
// meeting_earlier): none while EarlierMeetingsInAnswers is off. ErrRecordingDeleted after a delete, ErrNotFound with no
// upload of it.
func (e *engine) EarlierMaterial(rawID, query string) ([]EarlierMeeting, error) {
	id, ok := RecordingID(rawID)
	if !ok {
		return nil, ErrNotFound
	}
	if gone := e.Store.tombstoned(id); gone {
		return nil, ErrRecordingDeleted
	}
	r, ok := e.Store.Recording(id)
	if !ok {
		return nil, ErrNotFound
	}
	if !e.EarlierMeetingsInAnswers {
		return nil, nil
	}
	return e.earlierMeetings(r, query), nil
}

// MeetingMaterial is the material for a question asked during recording id's meeting; question ranks the earlier
// meetings. ErrRecordingDeleted after a delete, ErrNotFound with no upload of it.
func (e *engine) MeetingMaterial(rawID, question string) (MeetingMaterial, error) {
	l, r, err := e.LiveRead(rawID)
	if err != nil {
		return MeetingMaterial{}, err
	}
	m := MeetingMaterial{Title: r.Title, Language: r.Language, Lines: latestLines(l.Segments, materialLiveRunes),
		EarlierAvailable: e.EarlierMeetingsInAnswers}
	if c := r.Calendar; c != nil {
		m.Calendar = &RecordingCalendar{Title: c.Title, Attendees: slices.Clone(c.Attendees), Location: c.Location}
	}
	for _, a := range l.Asks {
		if a.State == "answered" {
			a.Sources = slices.Clone(a.Sources)
			m.Asks = append(m.Asks, a)
		}
	}
	m.Photos = latestPhotos(e.PhotoTexts(string(r.ID)), materialPhotoRunes)
	if m.EarlierAvailable {
		m.Earlier = e.earlierMeetings(&r, question)
	}
	return m, nil
}

// latestPhotos are the last photos with words, at most n runes of them all (caption, recognized text and note), oldest
// first: the oldest one kept is cut to what is left, its caption first, then its text, then its note. The pure rule
// is livealgo.LatestPhotos.
func latestPhotos(photos []PhotoText, n int) []PhotoText {
	return fromAlgoPhotos(livealgo.LatestPhotos(toAlgoPhotos(photos), n))
}

// latestLines is the last live sentences with text, at most n runes of it, oldest first. The pure rule is
// livealgo.LatestLines.
func latestLines(segs []LiveSegment, n int) []LiveSegment {
	return fromAlgoSegments(livealgo.LatestLines(toAlgoSegments(segs), n))
}

// earlierMeetings are the meetings the material may hold besides r, ranked for question. Eligible: another recording
// still stored whose upload says it is a meeting (kind meeting) or whose minutes the user asked for, marked not
// private (a meeting with no mark counts as private), with minutes written. Never one that is a meeting only because
// a calendar item overlapped it, and never a note.
func (e *engine) earlierMeetings(r *Recording, question string) []EarlierMeeting {
	var attendees []string
	if r.Calendar != nil {
		attendees = r.Calendar.Attendees
	}
	here := livealgo.BuildMeetingTerms(question, r.Title, calendarHintTitle(r), attendees)
	type ranked struct {
		m     EarlierMeeting
		score int
		r     *Recording
	}
	var all []ranked
	zone := e.Store.Zone()
	for _, o := range e.Store.Recordings() {
		if o.ID == r.ID || !o.IsMeeting() || !o.MarkedNotPrivate() {
			continue
		}
		mins, err := e.Store.ReadMinutes(string(o.ID))
		if err != nil {
			continue
		}
		mins.ApplyRecordingSpan(o, zone)
		// Named by its minutes only: the recording's name may be the summary's title, made from the transcript.
		em := EarlierMeeting{ID: string(o.ID), Name: cmp.Or(mins.Title, mins.When), When: mins.When, Start: mins.Start, End: mins.End,
			Minutes:  materialMinutes(mins),
			Projects: e.materialProjects(o.Projects)}
		all = append(all, ranked{m: em, score: here.ScoreEarlierMeeting(toAlgoEarlierMeeting(&em)), r: o})
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if !a.r.StartedAt.Equal(b.r.StartedAt) {
			return a.r.StartedAt.After(b.r.StartedAt) // the more recent first
		}
		return a.r.ID < b.r.ID
	})
	out := make([]EarlierMeeting, 0, min(len(all), materialMaxEarlier))
	for _, x := range all[:min(len(all), materialMaxEarlier)] {
		out = append(out, x.m)
	}
	return out
}

// calendarHintTitle is the title of the phone's calendar hint only (calendarTitle falls back to the matched item).
// The pure field extraction is livealgo.CalendarHintTitle.
func calendarHintTitle(r *Recording) string {
	return livealgo.CalendarHintTitle(toAlgoCalendar(r.Calendar))
}

// materialMinutes is m reduced to what the material may hold. The reduction is livealgo.MaterialMinutes.
func materialMinutes(m *Minutes) Minutes {
	return fromAlgoMinutes(livealgo.MaterialMinutes(toAlgoMinutes(m)))
}

// materialProjects are the projects of slugs that are active, paused or done (not ignored or merged): name and
// status only.
func (e *engine) materialProjects(slugs []string) []EarlierProject {
	var out []EarlierProject
	for _, slug := range slugs {
		p, ok := e.Store.Project(slug)
		if !ok || !slices.Contains([]string{"active", "paused", "done"}, p.Status) ||
			slices.ContainsFunc(out, func(x EarlierProject) bool { return x.Slug == p.Slug }) {
			continue
		}
		out = append(out, EarlierProject{Slug: p.Slug, Name: p.Name, Status: p.Status})
	}
	return out
}
