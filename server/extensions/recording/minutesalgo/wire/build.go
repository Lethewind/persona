// This file holds the pure value contracts for the merge-notes, minutes-build
// and Markdown-render algorithms extracted from the recording writers for
// Wave B2-4b (Tracking #34719). The merge-note shapes mirror
// prompts.KBMinutesPart / KBMinutesNote field for field; the built Minutes and
// its sections are the strong, citation-resolved result BuildMinutes returns
// and RenderMinutes renders. Exported shapes only: no logic and no
// non-standard-library dependency here.
//
// The algorithms themselves live in the parent minutesalgo package, which
// aliases these types under their short names.
//
//persona:layer contract
package wire

import "time"

// MergeNote is one item of a chunk's notes for the merging call, mirroring
// prompts.KBMinutesNote. Line, Photo and Artifact are the citation coordinates
// (zero when absent); Speaker is the resolved speaker marker ("" without a
// timeline).
type MergeNote struct {
	Line, Photo, Artifact                  int
	Text, Who, By, DueDate, Topic, Speaker string
}

// MergePart is one chunk's notes for the merging call, mirroring
// prompts.KBMinutesPart. From and To are the first and last lines' clock times.
type MergePart struct {
	Part                             int
	From, To, Where                  string
	Attendees                        []string
	Points, Decisions, Actions, Open []MergeNote
	Debates                          []MergeDebate
}

// ActionID is a renumbered minutes action id ("a1", "a2", ...). It is a named
// type rather than a bare string so the wire-types ratchet sees a closed id
// vocabulary.
type ActionID string

// ArtifactKind identifies what kind of shared material was referenced,
// mirroring recordingwire.ArtifactKind. It is a closed set.
type ArtifactKind string

const (
	ArtifactDoc   ArtifactKind = "doc"
	ArtifactImage ArtifactKind = "image"
	ArtifactFile  ArtifactKind = "file"
	ArtifactLink  ArtifactKind = "link"
)

// Valid reports whether k is one of the known artifact kinds.
func (k ArtifactKind) Valid() bool {
	switch k {
	case ArtifactDoc, ArtifactImage, ArtifactFile, ArtifactLink:
		return true
	}
	return false
}

// BuiltPoint is one kept point or decision after citation resolution and deduplication.
type BuiltPoint struct {
	Text     string
	At       float64
	Photo    int
	Artifact int
	Who      string
}

// BuiltItem is one kept open question.
type BuiltItem struct {
	Text     string
	At       float64
	Photo    int
	Artifact int
}

// BuiltAction is one kept action item with its renumbered id.
type BuiltAction struct {
	ID       ActionID
	Who      string
	What     string
	By       string
	DueDate  string
	At       float64
	Photo    int
	Artifact int
}

// ReferenceSource is the host's shared-material record BuildReferences reads.
// It carries only the fields the reference list renders.
type ReferenceSource struct {
	N                int
	Kind             ArtifactKind
	Title            string
	URL              string
	Sharer           string
	At               float64
	HasImage         bool
	UnreadableReason string
}

// MinutesReference is one referenced shared material in the minutes'
// "Referenced material" list.
type MinutesReference struct {
	N                int
	Kind             ArtifactKind
	Title            string
	URL              string
	Sharer           string
	At               float64
	Cited            bool
	HasImage         bool
	UnreadableReason string
}

// Minutes is the pure, built minutes shape BuildMinutes returns and the Markdown
// renderers read. It carries the summary card and disagreements in their strong
// contract shapes; References and the truncation flags are filled by the host
// after the build.
type Minutes struct {
	Title              string
	When               string
	Where              string
	Attendees          []string
	Points             []BuiltPoint
	Decisions          []BuiltPoint
	Actions            []BuiltAction
	Open               []BuiltItem
	Overview           *Overview
	Debates            []StoredDebate
	References         []MinutesReference
	Partial            bool
	MaterialsTruncated bool
	Language           string
	Markdown           string
	Start              time.Time
	End                time.Time
	ModelTitle         string
}

// BuildInput is everything BuildMinutes needs from the host: the strong model
// answer, the read lines and the recording/calendar facts the host resolves
// (titles, people, time span and the debate storage span). The caller supplies
// the already-localized untitled title so the algorithm stays free of i18n.
type BuildInput struct {
	Answer Answer
	Read   []Line

	Zone     *time.Location
	Language string
	Numbered bool

	// Title fallbacks, resolved by the host in the same order the writers used.
	RecordingTitle string
	CalendarTitle  string
	UntitledTitle  string
	ModelTitle     string

	// Time display values the host formats through the recording wire rules.
	When  string
	Start time.Time
	End   time.Time
	Day   string

	// Where and people facts.
	CalendarLocation  string
	People            []string
	Joined            bool
	CalendarAttendees []string

	// StoreSpan is true when built debates keep each position's line span and
	// unreliable-timing flag (hub-transcribed meeting whose speakers are not
	// cleared).
	StoreSpan bool
}

// RenderLabels are the already-translated, layout-independent words and
// parameterized sentences the minutes Markdown needs. Every i18n key is
// resolved by the host; the dynamic arguments arrive already escaped by the
// caller's Escape callback where the old layout escaped them.
type RenderLabels struct {
	// Static translated headings and notes.
	Points             string
	Decisions          string
	Actions            string
	Open               string
	Conclusions        string
	Decided            string
	References         string
	AINote             string
	Partial            string
	MaterialsTruncated string
	ListSep            string

	// Parameterized sentences, fully resolved by the host.
	Who                func(who string) string
	When               func(when string) string
	Where              func(where string) string
	Attendees          func(names string) string
	Owner              func(who string) string
	By                 func(by string) string
	Photo              func(n int) string
	Material           func(n int) string
	MaterialNamed      func(n int, title string) string
	MaterialUnreadable func(reason string) string
}

// RenderOptions controls the minutes Markdown renderer. Clock formats a
// seconds offset as the "[HH:MM:SS] " prefix; Escape applies the layout's text
// escaping (identity for the legacy layout, star-escaping for the overview);
// Debate is the reused disagreement-section options whose Clock/Escape/Who the
// host wires to the same layout and speaker resolver.
type RenderOptions struct {
	Labels RenderLabels
	Clock  func(sec float64) string
	Escape func(string) string
	Debate DebateRenderOptions
}
