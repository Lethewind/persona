package guide

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type Guide struct {
	AppID     uint32             `json:"appid"`
	GameName  string             `json:"game_name"`
	Revision  workspace.Revision `json:"revision"`
	UpdatedAt time.Time          `json:"updated_at"`
	Content
	NewsCheckedAt time.Time                `json:"news_checked_at,omitzero"`
	PatchReviews  []PatchReview            `json:"patch_reviews,omitempty"`
	ReaderState   ReaderState              `json:"reader_state"`
	PersonalNotes []PersonalNote           `json:"personal_notes,omitempty"`
	DrillStats    map[string]DrillProgress `json:"drill_stats,omitempty"`
}

type Content struct {
	Subtitle string           `json:"subtitle,omitempty"`
	Tags     []string         `json:"tags,omitempty"`
	Modules  []string         `json:"modules,omitempty"`
	Stages   []Stage          `json:"stages"`
	Chapters []Chapter        `json:"chapters,omitempty"`
	Entries  []Entry          `json:"entries,omitempty"`
	Builds   []Build          `json:"builds,omitempty"`
	Tables   []ReferenceTable `json:"tables,omitempty"`
	Sources  []Source         `json:"sources,omitempty"`
	Drills   []Drill          `json:"drills,omitempty"`
}

type Stage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Chapter struct {
	ID         string    `json:"id"`
	Stage      string    `json:"stage"`
	Kind       string    `json:"kind,omitempty"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	EntryIDs   []string  `json:"entry_ids,omitempty"`
	SourceRefs []string  `json:"source_refs,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
}

type Kind string

const (
	Mechanic  Kind = "mechanic"
	Item      Kind = "item"
	Boss      Kind = "boss"
	Character Kind = "character"
	Quest     Kind = "quest"
	General   Kind = "general"
)

type Entry struct {
	ID              string             `json:"id"`
	Kind            Kind               `json:"kind"`
	Title           string             `json:"title"`
	Aliases         []string           `json:"aliases,omitempty"`
	Summary         string             `json:"summary,omitempty"`
	Body            string             `json:"body,omitempty"`
	Stage           string             `json:"stage"`
	RelatedIDs      []string           `json:"related_ids,omitempty"`
	SourceRefs      []string           `json:"source_refs,omitempty"`
	VerifiedVersion string             `json:"verified_version,omitempty"`
	Revision        workspace.Revision `json:"revision"`
}

type Build struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Stage        string   `json:"stage"`
	Idea         string   `json:"idea"`
	Requirements []string `json:"requirements,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	Priority     string   `json:"priority,omitempty"`
	Rotation     string   `json:"rotation,omitempty"`
	Weaknesses   []string `json:"weaknesses,omitempty"`
	AvoidWhen    string   `json:"avoid_when,omitempty"`
	EntryIDs     []string `json:"entry_ids,omitempty"`
	Version      string   `json:"version,omitempty"`
}

type ReferenceTable struct {
	ID      string         `json:"id"`
	Stage   string         `json:"stage"`
	Title   string         `json:"title"`
	Columns []string       `json:"columns"`
	Rows    []ReferenceRow `json:"rows"`
	Tags    []string       `json:"tags,omitempty"`
}

type ReferenceRow struct {
	ID       string   `json:"id"`
	EntryRef string   `json:"entry_ref,omitempty"`
	Cells    []string `json:"cells"`
}

type Source struct {
	ID          string    `json:"id"`
	Stage       string    `json:"stage,omitempty"`
	URL         string    `json:"url"`
	Title       string    `json:"title"`
	Note        string    `json:"note,omitempty"`
	PublishedAt time.Time `json:"published_at,omitzero"`
	Version     string    `json:"version,omitempty"`
}

type Drill struct {
	ID          string   `json:"id"`
	Stage       string   `json:"stage"`
	Title       string   `json:"title"`
	Prompt      string   `json:"prompt"`
	Choices     []string `json:"choices"`
	AnswerIndex int      `json:"answer_index"`
	Explanation string   `json:"explanation,omitempty"`
	Difficulty  string   `json:"difficulty,omitempty"`
}

type DrillProgress struct {
	Attempts      int       `json:"attempts"`
	Correct       int       `json:"correct"`
	LastAttemptAt time.Time `json:"last_attempt_at"`
}

type SpoilerPolicy string

const (
	CurrentStageOnly SpoilerPolicy = "current_stage_only"
	AllowNextStage   SpoilerPolicy = "allow_next_stage"
	Unrestricted     SpoilerPolicy = "unrestricted"
)

type ReaderState struct {
	CurrentStage  string        `json:"current_stage"`
	SpoilerPolicy SpoilerPolicy `json:"spoiler_policy"`
	LastChapterID string        `json:"last_chapter_id,omitempty"`
	LastReadAt    time.Time     `json:"last_read_at,omitzero"`
	FavoriteIDs   []string      `json:"favorite_ids,omitempty"`
	Pinned        bool          `json:"pinned,omitempty"`
}

type PersonalNote struct {
	ID        string `json:"id"`
	ChapterID string `json:"chapter_id,omitempty"`
	EntryID   string `json:"entry_id,omitempty"`
	Body      string `json:"body"`
	Detached  bool   `json:"detached,omitempty"`
}

type PatchID struct {
	GID  string `json:"gid"`
	Date int64  `json:"date"`
}

type PatchReview struct {
	PatchID
	Title        string   `json:"title"`
	CandidateIDs []string `json:"candidate_ids,omitempty"`
	ReviewedIDs  []string `json:"reviewed_ids,omitempty"`
}
