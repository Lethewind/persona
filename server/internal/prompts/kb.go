package prompts

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// KBOwner supplies the owner and the language of newly generated knowledge text
// ("English", "日本語"; "" keeps the historical Chinese bytes). Recording callers
// choose the recording's language first; other calls use the owner's current language.
// Original source content and existing names remain in their recorded language.
type KBOwner struct {
	Owner        string
	Language     string
	Speakers     bool
	MeSpeaker    string // anonymous speaker id (for example "S2") marked as the owner, when known
	Artifacts    bool
	Online       bool
	PersonaSpoke bool // true when Persona itself spoke in the meeting (〔Persona〕 lines)
	Merge        bool // set by RenderKBMinutesMerge: the merged minutes of a long meeting (kb/minutes_card's topic budget)
}

func RenderKBCompress(o KBOwner) string { return render("kb/compress", o) }
func RenderKBProject(o KBOwner) string {
	o.Owner = displayOwner(o.Language, o.Owner)
	return render("kb/project", o)
}
func RenderKBItems(o KBOwner) string { return render("kb/items", o) }

func displayOwner(language, owner string) string {
	if owner = strings.TrimSpace(owner); owner != "" {
		return owner
	}
	switch language {
	case "English":
		return "the owner"
	case "日本語":
		return "オーナー"
	default:
		return "档案主人"
	}
}

// RenderKBRecording is the system prompt for summarizing a recording's transcript (kb/recording).
func RenderKBRecording(o KBOwner) string { return render("kb/recording", o) }

// RenderKBReadme is the README.md at the top of the data dir (kb/readme).
func RenderKBReadme() string { return render("kb/readme", nil) }

// KnownProject is a project the models may name (kb/known_projects).
type KnownProject struct {
	Pinned  string
	Name    string
	Aliases []string
	OneLine string // where it is now: lets the model see that differently named work is the same project
}

// KBCompressInput is a chat's summary so far and its new messages (kb/compress_input).
type KBCompressInput struct {
	Language  string // Instruction language; source fields remain unchanged.
	Pinned    string
	People    []KBPinnedPerson
	Name      string
	Kind      string // dm | group | bot | mail | moment | pr | issue
	Automated bool   // mail from a notification / marketing address
	Projects  []KnownProject
	Tags      []string
	Summary   string
	News      string
}

func RenderKBCompressInput(in KBCompressInput) string { return render("kb/compress_input", in) }

// KBPinnedPerson is a person whose confirmed facts constrain compression.
type KBPinnedPerson struct{ Name, Pinned string }

// KBProjectChat is a chat linked to a project, its summary clipped, and its state at the source (open, merged, closed;
// "" none reported) with the day it got there.
type KBProjectChat struct {
	ID, Summary    string
	State, StateAt string
}

// KBProjectInput is a project's file, timeline, bounded direction memory and chats (kb/project_input).
type KBProjectInput struct {
	Language   string // Instruction language; source fields remain unchanged.
	Owner      string
	Pinned     string
	Name, Kind string
	Goal       string
	Aliases    []string
	Tags       []string
	Summary    string
	Log        []string
	Memory     *KBProjectMemory
	Chats      []KBProjectChat
	Moments    []KBMoment // Moments posts judged to be about it
}

// KBProjectMemory is the bounded, newest-first direction memory supplied to a project summary rewrite.
type KBProjectMemory struct {
	Outcomes  []KBProjectMemoryOutcome
	Decisions []KBProjectMemoryDecision
	Pitfalls  []KBProjectMemoryPitfall
}

type KBProjectMemoryOutcome struct {
	ID, Text, When, Verification, By string
	Links                            []string
	Unaccepted                       bool
}

// KBProjectMemoryDecision carries a result only when its durable record ID identifies an outcome in the bounded input.
type KBProjectMemoryDecision struct {
	ID, Question, Choice, Reason, Result string
	When, Verification, By               string
	Unaccepted                           bool
}

type KBProjectMemoryPitfall struct {
	Text, When, Verification, By string
	Unaccepted                   bool
}

// KBMoment is a Moments post put before a model: who, when, how many comments, its text clipped, and (when judged
// before) how it bears on the project.
type KBMoment struct {
	ID, Author, At, Text, Note string
	Comments                   int
}

// KBDedupeProject is one side of a possible duplicate.
type KBDedupeProject struct {
	Language                     string // Instruction language; source fields remain unchanged.
	Key                          string // "A" | "B"
	Name, OneLine, Goal, Summary string
	Aliases, Chats               []string
	People                       int
}

// KBDedupeInput is two projects that may be one (kb/dedupe_input); Shared is how many people they have in common.
type KBDedupeInput struct {
	Language string // Instruction language; source fields remain unchanged.
	A, B     KBDedupeProject
	Shared   int
}

// RenderKBDedupe is the system prompt deciding whether two projects are the same work (kb/dedupe).
func RenderKBDedupe(o KBOwner) string             { return render("kb/dedupe", o) }
func RenderKBDedupeInput(in KBDedupeInput) string { return render("kb/dedupe_input", in) }

// KBMomentsLinkInput is a project and Moments posts its keywords found (kb/moments_link_input).
type KBMomentsLinkInput struct {
	Language                     string // Instruction language; source fields remain unchanged.
	Name, OneLine, Goal, Summary string
	Aliases, Keywords            []string
	Posts                        []KBMoment
}

// RenderKBMomentsLink is the system prompt picking the posts that are about a project (kb/moments_link).
func RenderKBMomentsLink(o KBOwner) string { return render("kb/moments_link", o) }
func RenderKBMomentsLinkInput(in KBMomentsLinkInput) string {
	return render("kb/moments_link_input", in)
}

func RenderKBProjectInput(in KBProjectInput) string {
	in.Owner = displayOwner(in.Language, in.Owner)
	return render("kb/project_input", in)
}

// KBItem is one document, meeting or event to tag.
type KBItem struct {
	Pinned string
	Key    string // kind/id
	Kind   string // docs | meetings | events
	Title  string
	At     time.Time // local time; zero when unknown
	Where  string
}

// KBItemsInput is a batch of items to tag (kb/items_input).
type KBItemsInput struct {
	Language string // Instruction language; source fields remain unchanged.
	Projects []KnownProject
	Tags     []string
	Items    []KBItem
}

func RenderKBItemsInput(in KBItemsInput) string { return render("kb/items_input", in) }

// KBRecordingInput is one recording to summarize (kb/recording_input): Start in the user's zone, the transcript as
// transcript.md has it (clipped).
type KBRecordingInput struct {
	Pinned, Title, Device, Language string
	Start                           time.Time
	Minutes                         int
	Projects                        []KnownProject
	Tags                            []string
	Transcript                      string
}

func RenderKBRecordingInput(in KBRecordingInput) string { return render("kb/recording_input", in) }

// RenderKBRecordingTitle is the system prompt naming a recording while it records (kb/recording_title, #8873).
func RenderKBRecordingTitle(o KBOwner) string { return render("kb/recording_title", o) }

// KBRecordingTitleInput is a recording still recording, to name (kb/recording_title_input): a meeting or a note, its
// start in the user's zone, the minutes recorded so far, the phone's language, the title the last call gave ("" none)
// and the transcript so far, its start and its latest part when it is long.
type KBRecordingTitleInput struct {
	Meeting                       bool
	Start                         time.Time
	Minutes                       int
	Language, Current, Transcript string
}

func RenderKBRecordingTitleInput(in KBRecordingTitleInput) string {
	return render("kb/recording_title_input", in)
}

// RenderKBMinutes is the system prompt for a meeting recording's minutes, or a part's notes (kb/minutes).
func RenderKBMinutes(o KBOwner) string { return render("kb/minutes", o) }

// RenderKBMinutesMerge is the system prompt merging the parts' notes of a long meeting into its minutes
// (kb/minutes_merge), with the merged card's topic budget (Merge).
func RenderKBMinutesMerge(o KBOwner) string {
	o.Merge = true
	return render("kb/minutes_merge", o)
}

// KBMinutesInput is a meeting recording to make minutes of (kb/minutes_input, kb/minutes_meeting): times in the user's
// zone; Title the user's or the calendar's; Meeting the knowledge base's calendar item; Attendees and Location the
// phone calendar's; Participants who the meeting platform says joined (Attendees empty then, #28751). Part of Parts
// (both 1 for a transcript read at once); Transcript is that part's numbered lines, the meeting's photos ("[P3] …
// photo: …", their words only) among them.
type KBMinutesInput struct {
	Pinned, Title, Meeting, Location, Weekday, Language string
	Attendees, Participants                             []string
	Start, End                                          time.Time
	Minutes                                             int
	Part, Parts                                         int
	Transcript                                          string
}

func RenderKBMinutesInput(in KBMinutesInput) string { return render("kb/minutes_input", in) }

// KBMinutesNote is an item of a part's notes: Line the transcript line it cites, or Photo the photo (Line 0 then); Who,
// By and DueDate as the part said; Topic the title of the part's topic a point or decision is in ("" none, #6563);
// Speaker is the anonymous speaker marker of Line when a timeline is present ("" otherwise, #17674).
type KBMinutesNote struct {
	Line, Photo, Artifact                  int
	Text, Who, By, DueDate, Topic, Speaker string
}

// KBMinutesDebateAlso is an additional supporting citation in a part's disagreement notes for the merging call (#17674).
type KBMinutesDebateAlso struct {
	Line            int
	Speaker, Holder string
}

// KBMinutesDebatePosition is one side of a disagreement in a part's notes for the merging call (#16728, #17674).
type KBMinutesDebatePosition struct {
	Line            int
	Stance, Who     string
	Speaker, Holder string
	Also            []KBMinutesDebateAlso
}

// KBMinutesDebate is a disagreement in a part's notes for the merging call (#16728): each position and any outcome
// carries the transcript line number it cites.
type KBMinutesDebate struct {
	Question, Topic string
	Settled         bool
	Positions       []KBMinutesDebatePosition
	OutcomeText     string
	OutcomeLine     int
}

// KBMinutesPart is a part's notes, From and To its first and last lines' clock times.
type KBMinutesPart struct {
	Part                             int
	From, To, Where                  string
	Attendees                        []string
	Points, Decisions, Actions, Open []KBMinutesNote
	Debates                          []KBMinutesDebate
}

// KBMinutesMergeInput is a long meeting's parts' notes to merge (kb/minutes_merge_input).
type KBMinutesMergeInput struct {
	Meeting KBMinutesInput
	Parts   []KBMinutesPart
}

func RenderKBMinutesMergeInput(in KBMinutesMergeInput) string {
	return render("kb/minutes_merge_input", in)
}

// RenderKBDayRecap is the system prompt noting one chunk (an hour at most) of an all-day recording (kb/day_recap).
func RenderKBDayRecap(o KBOwner) string { return render("kb/day_recap", o) }

// RenderKBDayRecapMerge is the system prompt merging an all-day recording's chunks' notes into the day's recap
// (kb/day_recap_merge).
func RenderKBDayRecapMerge(o KBOwner) string { return render("kb/day_recap_merge", o) }

// KBDayRecapDay is an all-day recording as the recap's prompts name it (kb/day_recap_day): Day its date (YYYY-MM-DD)
// in Zone, Title the user's, Part its part when above 1.
type KBDayRecapDay struct {
	Pinned, Title, Day, Weekday, Zone, Language string
	Part                                        int
}

// KBDayRecapInput is one chunk of an all-day recording to note (kb/day_recap_input): From and To its first and last
// lines' clock times, Transcript its lines ("[N] HH:MM text").
type KBDayRecapInput struct {
	Day                  KBDayRecapDay
	From, To, Transcript string
}

func RenderKBDayRecapInput(in KBDayRecapInput) string { return render("kb/day_recap_input", in) }

// KBDayMeeting is a meeting the knowledge base knows of on the day, numbered N for the model: one of the user's
// meeting recordings (Kind recordings, From and To its span) or a calendar item (meetings, events: To zero).
type KBDayMeeting struct {
	N           int
	Kind, Title string
	From, To    time.Time
}

// KBDayRecapEntry is a candidate timeline entry of a chunk's notes: its first and last lines, meeting or outside.
type KBDayRecapEntry struct {
	FromLine, ToLine int
	Kind, Title      string
	Points           []KBMinutesNote
}

// KBDayRecapChunk is a chunk's notes for the merge, From and To its first and last lines' clock times.
type KBDayRecapChunk struct {
	From, To, Summary string
	Entries           []KBDayRecapEntry
	Actions           []KBMinutesNote
}

// KBDayRecapMergeInput is an all-day recording's chunks' notes to merge into its recap (kb/day_recap_merge_input),
// with the day's known meetings; Partial: chunks from the middle of the day were left out.
type KBDayRecapMergeInput struct {
	Day      KBDayRecapDay
	Meetings []KBDayMeeting
	Chunks   []KBDayRecapChunk
	Partial  bool
}

func RenderKBDayRecapMergeInput(in KBDayRecapMergeInput) string {
	return render("kb/day_recap_merge_input", in)
}

// KBDigestEntry is one project or chat in the digest.
type KBDigestEntry struct {
	ID, Name, Importance, OneLine string
	Relevance                     int
}

// KBDigest is the most important projects and chats, for the assistant's live snapshot (kb/digest).
type KBDigest struct {
	Language        string // Instruction language; source fields remain unchanged.
	Projects, Chats []KBDigestEntry
}

func RenderKBDigest(d KBDigest) string { return render("kb/digest", d) }

// Defined in the contract package kbwire (docs/server/architecture.md "Contract packages"); the old names stay.
type (
	KBContext = kbwire.ChatContext
	KBProject = kbwire.ChatProject
)
