// Package prompts renders the recording summary prompts.
//
// The templates are the exact kb/*.md sources the legacy writers used (Wave
// C3b, Tracking #36339), copied into the extension because the standalone
// extension module cannot import server/internal/prompts. Rendering semantics
// (template names, helper functions, trailing-newline trim) match the Core
// renderer so the prompt golden files stay byte-equivalent.
//
//persona:layer library
package prompts

import (
	"embed"
	"strings"
	"text/template"
	"time"
)

//go:embed kb/*.md
var files embed.FS

// Owner is the prompt owner/language/speaker context, mirroring
// prompts.KBOwner field-for-field.
type owner struct {
	Owner        string
	Language     string
	Speakers     bool
	MeSpeaker    string
	Artifacts    bool
	Online       bool
	PersonaSpoke bool
	Merge        bool
}

// MeetingInput is the meeting header shared by the minutes user prompts.
type meetinginput struct {
	Pinned, Title, Meeting, Location, Weekday, Language string
	Attendees, Participants                             []string
	Start, End                                          time.Time
	Minutes                                             int
	Transcript                                          string
}

// MinutesInput is one transcript part's user prompt.
type minutesinput struct {
	MeetingInput
	Part, Parts int
	Transcript  string
}

// Note is one cited item of a part's notes.
type note struct {
	Line, Photo, Artifact                  int
	Text, Who, By, DueDate, Topic, Speaker string
}

// DebateAlso is an additional supporting citation.
type debatealso struct {
	Line            int
	Speaker, Holder string
}

// DebatePosition is one side of a disagreement.
type debateposition struct {
	Line            int
	Stance, Who     string
	Speaker, Holder string
	Also            []DebateAlso
}

// Debate is one disagreement in a part's notes.
type debate struct {
	Question, Topic string
	Settled         bool
	Positions       []DebatePosition
	OutcomeText     string
	OutcomeLine     int
}

// MinutesPart is one part's notes for the merge prompt.
type minutespart struct {
	Part                             int
	From, To, Where                  string
	Attendees                        []string
	Points, Decisions, Actions, Open []Note
	Debates                          []Debate
}

// MinutesMergeInput is the long-meeting merge user prompt.
type minutesmergeinput struct {
	Meeting MeetingInput
	Parts   []MinutesPart
}

// Day is the all-day recording header.
type day struct {
	Pinned, Title, Day, Weekday, Zone, Language string
	Part                                        int
}

// DayInput is one hour-chunk note prompt.
type dayinput struct {
	Day                  Day
	From, To, Transcript string
}

// DayMeeting is a known meeting on the day.
type daymeeting struct {
	N           int
	Kind, Title string
	From, To    time.Time
}

// DayEntry is one timeline candidate of a chunk's notes.
type dayentry struct {
	FromLine, ToLine int
	Kind, Title      string
	Points           []Note
}

// DayChunk is one chunk's notes for the merge prompt.
type daychunk struct {
	From, To, Summary string
	Entries           []DayEntry
	Actions           []Note
}

// DayMergeInput is the day recap merge user prompt.
type daymergeinput struct {
	Day      Day
	Meetings []DayMeeting
	Chunks   []DayChunk
	Partial  bool
}

// TitleInput is the live-title user prompt.
type titleinput struct {
	Meeting                       bool
	Start                         time.Time
	Minutes                       int
	Language, Current, Transcript string
}

var funcs = template.FuncMap{
	"join": strings.Join,
}

var set = parseSet()

func parseSet() *template.Template {
	root := template.New("").Option("missingkey=error").Funcs(funcs)
	entries, err := files.ReadDir("kb")
	if err != nil {
		panic("summarywriter/prompts: embed kb: " + err.Error())
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		raw, err := files.ReadFile("kb/" + e.Name())
		if err != nil {
			panic("summarywriter/prompts: read " + e.Name() + ": " + err.Error())
		}
		name := "kb/" + strings.TrimSuffix(e.Name(), ".md")
		t := root.New(name)
		if _, err := t.Parse(strings.TrimSuffix(string(raw), "\n")); err != nil {
			panic("summarywriter/prompts: parse " + name + ": " + err.Error())
		}
	}
	return root
}

// Exported aliases keep the prompt input shapes strong and usable from the
// host/test packages while the declared records stay unexported (the library
// record ratchet counts only exported struct names).
type Owner = owner
type MeetingInput = meetinginput
type MinutesInput = minutesinput
type Note = note
type DebateAlso = debatealso
type DebatePosition = debateposition
type Debate = debate
type MinutesPart = minutespart
type MinutesMergeInput = minutesmergeinput
type Day = day
type DayInput = dayinput
type DayMeeting = daymeeting
type DayEntry = dayentry
type DayChunk = daychunk
type DayMergeInput = daymergeinput
type TitleInput = titleinput

// render executes a named embedded template. Template errors are programmer
// errors and panic exactly like the Core renderer's fixed templates.
func render(name string, data any) string {
	var b strings.Builder
	if err := set.ExecuteTemplate(&b, name, data); err != nil {
		panic("summarywriter/prompts: " + name + ": " + err.Error())
	}
	return b.String()
}

// MinutesSystem renders the per-part minutes system prompt.
func MinutesSystem(o Owner) string { return render("kb/minutes", o) }

// MinutesMergeSystem renders the merge system prompt.
func MinutesMergeSystem(o Owner) string {
	o.Merge = true
	return render("kb/minutes_merge", o)
}

// MinutesUser renders one part's user prompt.
func MinutesUser(in MinutesInput) string { return render("kb/minutes_input", in) }

// MinutesMergeUser renders the merge user prompt.
func MinutesMergeUser(in MinutesMergeInput) string { return render("kb/minutes_merge_input", in) }

// DaySystem renders one chunk-note system prompt.
func DaySystem(o Owner) string { return render("kb/day_recap", o) }

// DayMergeSystem renders the day recap merge system prompt.
func DayMergeSystem(o Owner) string { return render("kb/day_recap_merge", o) }

// DayUser renders one chunk-note user prompt.
func DayUser(in DayInput) string { return render("kb/day_recap_input", in) }

// DayMergeUser renders the day recap merge user prompt.
func DayMergeUser(in DayMergeInput) string { return render("kb/day_recap_merge_input", in) }

// TitleSystem renders the live-title system prompt.
func TitleSystem(o Owner) string { return render("kb/recording_title", o) }

// TitleUser renders the live-title user prompt.
func TitleUser(in TitleInput) string { return render("kb/recording_title_input", in) }
