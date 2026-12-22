package summarywriter

import (
	"time"

	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
)

// Meta is the exact meta.json contract (the same frozen mirror docwriter uses).
type Meta = matwire.Recording

// Kind vocabulary.
type Kind = matwire.Kind

const (
	KindNote    Kind = materialalgo.KindNote
	KindMeeting Kind = materialalgo.KindMeeting
	KindDay     Kind = materialalgo.KindDay
)

// MinutesState is the closed lifecycle vocabulary.
type MinutesState = matwire.MinutesState

// --- minutes.json wire shapes (mirror recordingwire.Minutes) -----------------

// minutePoint is a persisted point or decision.
type minutePoint struct {
	Text     string  `json:"text"`
	At       float64 `json:"at"`
	Photo    int     `json:"photo,omitempty"`
	Artifact int     `json:"artifact,omitempty"`
	Who      string  `json:"who,omitempty"`
}

// minuteItem is a persisted open question.
type minuteItem struct {
	Text     string  `json:"text"`
	At       float64 `json:"at"`
	Photo    int     `json:"photo,omitempty"`
	Artifact int     `json:"artifact,omitempty"`
}

// minuteAction is a persisted action item.
type minuteAction struct {
	ID       string  `json:"id"`
	Who      string  `json:"who,omitempty"`
	What     string  `json:"what"`
	By       string  `json:"by,omitempty"`
	DueDate  string  `json:"due_date,omitempty"`
	At       float64 `json:"at"`
	Photo    int     `json:"photo,omitempty"`
	Artifact int     `json:"artifact,omitempty"`
	TodoID   string  `json:"todo_id,omitempty"`
}

// minuteConclusion is a card conclusion.
type minuteConclusion struct {
	Text     string   `json:"text"`
	Strong   []string `json:"strong,omitempty"`
	At       float64  `json:"at"`
	Photo    int      `json:"photo,omitempty"`
	Artifact int      `json:"artifact,omitempty"`
}

// minuteBullet is a card bullet.
type minuteBullet struct {
	Text     string   `json:"text"`
	Strong   []string `json:"strong,omitempty"`
	At       float64  `json:"at"`
	Photo    int      `json:"photo,omitempty"`
	Artifact int      `json:"artifact,omitempty"`
	Who      string   `json:"who,omitempty"`
	Decision bool     `json:"decision,omitempty"`
}

// minuteTopic is a card topic.
type minuteTopic struct {
	Title   string         `json:"title"`
	Icon    string         `json:"icon"`
	Bullets []minuteBullet `json:"bullets"`
}

// minuteGroup is a card group.
type minuteGroup struct {
	Title  string        `json:"title"`
	Topics []minuteTopic `json:"topics"`
}

// minuteOverview is the summary card.
type minuteOverview struct {
	Headline    string             `json:"headline,omitempty"`
	Conclusions []minuteConclusion `json:"conclusions,omitempty"`
	Groups      []minuteGroup      `json:"groups"`
}

// minuteDebateAlso is an additional supporter citation.
type minuteDebateAlso struct {
	At            float64 `json:"at"`
	Speaker       string  `json:"speaker,omitempty"`
	SpeakerUnsure bool    `json:"speaker_unsure,omitempty"`
	Who           string  `json:"who,omitempty"`
}

// minuteDebatePosition is one side.
type minuteDebatePosition struct {
	Stance        string             `json:"stance"`
	At            float64            `json:"at"`
	Speaker       string             `json:"speaker,omitempty"`
	SpeakerUnsure bool               `json:"speaker_unsure,omitempty"`
	Also          []minuteDebateAlso `json:"also,omitempty"`
	Who           string             `json:"who,omitempty"`
}

// minuteDebateOutcome is a settled outcome.
type minuteDebateOutcome struct {
	Text     string  `json:"text"`
	At       float64 `json:"at"`
	Decision *int    `json:"decision,omitempty"`
}

// minuteDebate is one disagreement.
type minuteDebate struct {
	Question  string                 `json:"question"`
	Topic     string                 `json:"topic,omitempty"`
	Status    string                 `json:"status"`
	At        float64                `json:"at"`
	Positions []minuteDebatePosition `json:"positions"`
	Outcome   *minuteDebateOutcome   `json:"outcome,omitempty"`
}

// minuteReference is a cited shared material.
type minuteReference struct {
	N                int     `json:"n"`
	Kind             string  `json:"kind"`
	Title            string  `json:"title,omitempty"`
	URL              string  `json:"url,omitempty"`
	Sharer           string  `json:"sharer,omitempty"`
	At               float64 `json:"at"`
	Cited            bool    `json:"cited,omitempty"`
	HasImage         bool    `json:"has_image,omitempty"`
	UnreadableReason string  `json:"unreadable_reason,omitempty"`
}

// minutesDoc is the persisted minutes.json contract.
type minutesDoc struct {
	Version            int               `json:"version"`
	Revision           int64             `json:"revision"`
	GeneratedAt        time.Time         `json:"generated_at"`
	Title              string            `json:"title"`
	When               string            `json:"when"`
	Where              string            `json:"where,omitempty"`
	Attendees          []string          `json:"attendees,omitempty"`
	Points             []minutePoint     `json:"points,omitempty"`
	Decisions          []minutePoint     `json:"decisions,omitempty"`
	Actions            []minuteAction    `json:"actions,omitempty"`
	Open               []minuteItem      `json:"open,omitempty"`
	Overview           *minuteOverview   `json:"overview,omitempty"`
	Debates            []minuteDebate    `json:"debates,omitempty"`
	References         []minuteReference `json:"references,omitempty"`
	Partial            bool              `json:"partial,omitempty"`
	MaterialsTruncated bool              `json:"materials_truncated,omitempty"`
	Language           string            `json:"language,omitempty"`
	Markdown           string            `json:"markdown"`
	Start              time.Time         `json:"start,omitzero"`
	End                time.Time         `json:"end,omitzero"`
}

// --- recap.json wire shapes (mirror recordingwire.DayRecap) ------------------

// recapSpan is a seconds range.
type recapSpan struct {
	From float64 `json:"from"`
	To   float64 `json:"to"`
}

// recapPoint is a timeline point.
type recapPoint struct {
	Text string  `json:"text"`
	At   float64 `json:"at"`
	Who  string  `json:"who,omitempty"`
}

// recapMeetingRef is the meeting reference on an entry.
type recapMeetingRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// recapEntry is one timeline entry.
type recapEntry struct {
	From    float64          `json:"from"`
	To      float64          `json:"to"`
	Kind    string           `json:"kind"`
	Title   string           `json:"title"`
	Meeting *recapMeetingRef `json:"meeting,omitempty"`
	Points  []recapPoint     `json:"points,omitempty"`
}

// recapAction is a suggested recap to-do.
type recapAction struct {
	ID      string  `json:"id,omitempty"`
	Who     string  `json:"who,omitempty"`
	What    string  `json:"what"`
	By      string  `json:"by,omitempty"`
	DueDate string  `json:"due_date,omitempty"`
	At      float64 `json:"at"`
	TodoID  string  `json:"todo_id,omitempty"`
}

// recapGap mirrors CoverageGap.
type recapGap struct {
	From   float64 `json:"from"`
	To     float64 `json:"to"`
	Reason string  `json:"reason,omitempty"`
}

// recapDoc is the persisted recap.json contract.
type recapDoc struct {
	Version     int           `json:"version"`
	Revision    int64         `json:"revision"`
	GeneratedAt time.Time     `json:"generated_at"`
	Day         string        `json:"day"`
	Covers      recapSpan     `json:"covers"`
	Final       bool          `json:"final"`
	FinalReason string        `json:"final_reason,omitempty"`
	Summary     string        `json:"summary"`
	Timeline    []recapEntry  `json:"timeline,omitempty"`
	Actions     []recapAction `json:"actions,omitempty"`
	Gaps        []recapGap    `json:"gaps,omitempty"`
	Partial     bool          `json:"partial,omitempty"`
	Language    string        `json:"language,omitempty"`
	Markdown    string        `json:"markdown"`
}
