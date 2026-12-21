// Package wire holds the pure data contracts of the photo and shared-meeting
// material algorithms extracted from the recording writers for Wave B2-4a
// (Tracking #34719). It is a contract package (listed in
// server/internal/archguard/testdata/contracts.txt): exported shapes and closed
// sets only, with no logic beyond closed-set validators and no non-standard-
// library dependency, so the hub module can map its JSON decoding models and
// recordingwire types to and from these values.
//
// The algorithms themselves live in the parent materialalgo package, which
// aliases these types under their short names.
//
//persona:layer contract
package wire

import (
	"time"

	minuteswire "github.com/nwverse/persona/server/extensions/recording/minutesalgo/wire"
)

// MIME is an image's media type. Meeting photos and artifacts accept only
// JPEG and PNG, the same closed pair the writers validated.
type MIME string

const (
	MIMEJPEG MIME = "image/jpeg"
	MIMEPNG  MIME = "image/png"
)

// Valid reports whether m is JPEG or PNG.
func (m MIME) Valid() bool {
	return m == MIMEJPEG || m == MIMEPNG
}

// PhotoID is a photo's id: the phone's lowercase UUID, the same in every retry
// of its upload. Named because the contract field is named ID.
type PhotoID string

// PhotoRef names a photo: its number and the phone's id.
type PhotoRef struct {
	N  int     `json:"n"`
	ID PhotoID `json:"id"`
}

// Photo is a meeting photo as the apps read it: Cited follows the current
// minutes, Forwarded says the hub sent it into the room.
type Photo struct {
	N         int       `json:"n"`
	ID        PhotoID   `json:"id"`
	At        float64   `json:"at"`
	Mime      MIME      `json:"mime"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	Text      string    `json:"text,omitempty"`
	Caption   string    `json:"caption,omitempty"`
	Note      string    `json:"note,omitempty"`
	Cited     bool      `json:"cited"`
	Forwarded bool      `json:"forwarded"`
	AddedAt   time.Time `json:"added_at"`
}

// PhotoUpload is a photo to add, as the HTTP layer checked it: ID the phone's
// (a lowercase UUID), At seconds from the recording's start, Data the decoded
// image of Mime, Width x Height pixels, Text and Caption trimmed and Digest of
// the request body so a retry with the same body is the same photo.
type PhotoUpload struct {
	ID            PhotoID
	At            float64
	Mime          MIME
	Data          []byte
	Width, Height int
	Text, Caption string
	Digest        string
}

// StoredPhoto is a photo in photos.json: Photo without Cited, with the request
// digest and Queued while it waits to go into the room.
type StoredPhoto struct {
	N         int       `json:"n"`
	ID        PhotoID   `json:"id"`
	At        float64   `json:"at"`
	Mime      MIME      `json:"mime"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	Text      string    `json:"text,omitempty"`
	Caption   string    `json:"caption,omitempty"`
	Note      string    `json:"note,omitempty"`
	Forwarded bool      `json:"forwarded,omitempty"`
	Queued    bool      `json:"queued,omitempty"`
	AddedAt   time.Time `json:"added_at"`
	Digest    string    `json:"digest"`
}

// PhotoBook is photos.json. Next is the next number (never reused); Rev is
// PartPhotos' revision and only goes up.
type PhotoBook struct {
	Next     int           `json:"next"`
	Rev      int64         `json:"rev"`
	Photos   []StoredPhoto `json:"photos"`
	Deleted  []PhotoRef    `json:"deleted,omitempty"`
	Withdraw []PhotoRef    `json:"withdraw,omitempty"`
}

// PhotoText is a listed photo's words the models read: the owner caption, the
// recognized text and the room note, each "" when there is none.
type PhotoText struct {
	N                   int
	At                  float64
	Caption, Text, Note string
}

// ArtifactKind identifies what kind of material was shared in an online
// meeting. Closed, mirroring recordingwire's ArtifactKind.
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

// ArtifactSource identifies where in the meeting the material came from.
// Closed, mirroring recordingwire's ArtifactSource.
type ArtifactSource string

const (
	ArtifactSourceMagicShare ArtifactSource = "magic_share"
	ArtifactSourceChat       ArtifactSource = "chat"
)

// Valid reports whether s is one of the known artifact sources.
func (s ArtifactSource) Valid() bool {
	return s == ArtifactSourceMagicShare || s == ArtifactSourceChat
}

// Named identifiers kept on a stored artifact for deduplication and
// traceability.
type (
	ArtifactID          string
	ArtifactShareID     string
	ArtifactMessageID   string
	ArtifactResourceKey string
)

// Artifact is one shared meeting material as the apps read it. Cited follows the
// current minutes; HasImage means the stored image bytes are served.
type Artifact struct {
	N                int             `json:"n"`
	ID               ArtifactID      `json:"id"`
	Kind             ArtifactKind    `json:"kind"`
	Source           ArtifactSource  `json:"source"`
	At               float64         `json:"at"`
	SharedAt         time.Time       `json:"shared_at,omitzero"`
	EndedAt          time.Time       `json:"ended_at,omitzero"`
	Sharer           string          `json:"sharer,omitempty"`
	ShareID          ArtifactShareID `json:"share_id,omitempty"`
	Title            string          `json:"title,omitempty"`
	URL              string          `json:"url,omitempty"`
	Content          string          `json:"content,omitempty"`
	Caption          string          `json:"caption,omitempty"`
	Note             string          `json:"note,omitempty"`
	UnreadableReason string          `json:"unreadable_reason,omitempty"`
	HasImage         bool            `json:"has_image,omitempty"`
	Mime             MIME            `json:"mime,omitempty"`
	Width            int             `json:"width,omitempty"`
	Height           int             `json:"height,omitempty"`
	Cited            bool            `json:"cited"`
	AddedAt          time.Time       `json:"added_at"`
	OwnerShared      bool            `json:"-"`
}

// ArtifactUpsert is a shared artifact to create or update, deduplicated by ID,
// ShareID or canonical URL.
type ArtifactUpsert struct {
	ID               ArtifactID
	Kind             ArtifactKind
	Source           ArtifactSource
	At               float64
	SharedAt         time.Time
	EndedAt          time.Time
	Sharer           string
	ShareID          ArtifactShareID
	MessageID        ArtifactMessageID
	ResourceKey      ArtifactResourceKey
	Title            string
	URL              string
	Content          string
	Caption          string
	Note             string
	UnreadableReason string
	ImageData        []byte
	Mime             MIME
	Width            int
	Height           int
	UsedOwnerToken   bool
	OwnerShared      bool
}

// StoredArtifact is one entry of artifacts.json.
type StoredArtifact struct {
	N                int                 `json:"n"`
	ID               ArtifactID          `json:"id"`
	Kind             ArtifactKind        `json:"kind"`
	Source           ArtifactSource      `json:"source"`
	At               float64             `json:"at"`
	SharedAt         time.Time           `json:"shared_at,omitzero"`
	EndedAt          time.Time           `json:"ended_at,omitzero"`
	Sharer           string              `json:"sharer,omitempty"`
	ShareID          ArtifactShareID     `json:"share_id,omitempty"`
	MessageID        ArtifactMessageID   `json:"message_id,omitempty"`
	ResourceKey      ArtifactResourceKey `json:"resource_key,omitempty"`
	Title            string              `json:"title,omitempty"`
	URL              string              `json:"url,omitempty"`
	Content          string              `json:"content,omitempty"`
	Caption          string              `json:"caption,omitempty"`
	Note             string              `json:"note,omitempty"`
	UnreadableReason string              `json:"unreadable_reason,omitempty"`
	HasImage         bool                `json:"has_image,omitempty"`
	Mime             MIME                `json:"mime,omitempty"`
	Width            int                 `json:"width,omitempty"`
	Height           int                 `json:"height,omitempty"`
	AddedAt          time.Time           `json:"added_at"`
	Version          int                 `json:"version,omitempty"`
	RoomQueued       bool                `json:"room_queued,omitempty"`
	RoomSentVersion  int                 `json:"room_sent_version,omitempty"`
	LastRoomQueuedAt time.Time           `json:"last_room_queued_at,omitzero"`
	RoomNotBefore    time.Time           `json:"room_not_before,omitzero"`
	OwnerShared      bool                `json:"owner_shared,omitempty"`
}

// ArtifactBook is artifacts.json.
type ArtifactBook struct {
	Next      int              `json:"next"`
	Rev       int64            `json:"rev"`
	Artifacts []StoredArtifact `json:"artifacts"`
}

// ArtifactText is a listed artifact's words and metadata the minutes model and
// artifacts.md read; models read words only, never raw image pixels.
type ArtifactText struct {
	N                int
	Kind             ArtifactKind
	Source           ArtifactSource
	At               float64
	Sharer           string
	Title            string
	URL              string
	Content          string
	Caption          string
	Note             string
	UnreadableReason string
	HasImage         bool
}

// RoomArtifact is a shared artifact queued for delivery into the live meeting
// room conversation.
type RoomArtifact struct {
	Artifact
	Version   int
	Updated   bool
	NotBefore time.Time
}

// ActionID is a renumbered minutes action id ("a1", ...). Named because the
// contract field is named ID.
type ActionID string

// TodoID is a confirmed to-do id an action keeps.
type TodoID string

// Point is one minutes point or decision; Who only when the transcript or
// calendar names the person. Photo/Artifact cite the shared material it came
// from (zero when none).
type Point struct {
	Text     string
	At       float64
	Photo    int
	Artifact int
	Who      string
}

// Item is an open question; At is seconds from the start.
type Item struct {
	Text     string
	At       float64
	Photo    int
	Artifact int
}

// Action is an action item: a suggested to-do until the user confirms it (then
// TodoID), with the deadline as said and the citation numbers.
type Action struct {
	ID       ActionID
	Who      string
	What     string
	By       string
	DueDate  string
	At       float64
	Photo    int
	Artifact int
	TodoID   TodoID
}

// Minutes is the subset of minutes.json the photo-citation drop rewrites: the
// four citation sections plus the summary card and settled debates. The card
// and debate shapes are the sibling minutesalgo contract types so normalization
// and outcome-index remapping keep one home.
type Minutes struct {
	Points    []Point
	Decisions []Point
	Actions   []Action
	Open      []Item
	Overview  *minuteswire.Overview
	Debates   []minuteswire.StoredDebate
}
