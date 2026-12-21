package kbdoc

import "time"

// DocKind names one logical document part of a domain record. The set is the
// closed vocabulary the Core commit use case knows how to store; a new kind is
// added together with its Core handling.
type DocKind string

const (
	DocMeta       DocKind = "meta"
	DocSegments   DocKind = "segments"
	DocTranscript DocKind = "transcript"
	DocSummary    DocKind = "summary"
	DocMinutes    DocKind = "minutes"
	DocRecap      DocKind = "recap"
	DocMeeting    DocKind = "meeting"
)

// AssetKind is the logical class of a bounded byte asset.
type AssetKind string

const (
	AssetImage AssetKind = "image"
	AssetFile  AssetKind = "file"
	AssetAudio AssetKind = "audio"
)

// BookName names one whole structured book inside a domain record. A book is a
// CAS-replaced JSON document (for example the ordered list of captured
// images or artifacts); the Core owns its schema and internal limits.
type BookName string

const (
	BookPhotos    BookName = "photos"
	BookArtifacts BookName = "artifacts"
	BookMeeting   BookName = "meeting"
)

// AssetID is the logical handle of one bounded asset. It is a single
// unreserved URL-safe segment, never a host path; callers read bytes back
// through the asset port by this id.
type AssetID string

// DomainID identifies the logical domain record a commit, receipt or snapshot
// belongs to. It is a single unreserved URL-safe segment.
type DomainID string

// AssetRef is the logical handle and metadata of a stored asset. It never
// carries a host path; callers read bytes back through the asset port by ID.
type AssetRef struct {
	ID       AssetID   `json:"id"`
	Kind     AssetKind `json:"kind"`
	MIME     string    `json:"mime"`
	Bytes    int64     `json:"bytes"`
	SHA256   string    `json:"sha256,omitempty"`
	Width    int       `json:"width,omitempty"`
	Height   int       `json:"height,omitempty"`
	Revision int64     `json:"revision"`
}

// AssetPut is one bounded asset write. Data is the decoded bytes for the
// in-process form; large or streamed media uses chunked reads and the dedicated
// audio channels rather than a one-shot put.
type AssetPut struct {
	ID     AssetID   `json:"id"`
	Kind   AssetKind `json:"kind"`
	MIME   string    `json:"mime"`
	Data   []byte    `json:"data"`
	SHA256 string    `json:"sha256,omitempty"`
}

// AssetChunk is one bounded read slice of an asset. Next is the offset for the
// following slice when HasMore is true.
type AssetChunk struct {
	Ref     AssetRef `json:"ref"`
	Data    []byte   `json:"data"`
	Next    int64    `json:"next,omitempty"`
	HasMore bool     `json:"has_more"`
}

// DocPart is one whole write of a logical document part. Content is normalized
// JSON or Markdown bytes. Revision is the CAS base: zero means create-only.
type DocPart struct {
	Kind     DocKind `json:"kind"`
	Name     string  `json:"name,omitempty"`
	Content  []byte  `json:"content"`
	Revision int64   `json:"revision,omitempty"`
}

// Commit is the single atomic multi-part write entry point. The Core takes the
// internal locks, writes its undo journal and makes the commit recoverable; the
// caller holds no lock and never sees a path.
type Commit struct {
	// DomainID is the logical entity id the parts belong to.
	DomainID DomainID `json:"domain_id"`
	// IdempotencyKey replays the same commit without duplicating its effect.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// BaseRevision is the record revision the caller based the commit on; zero
	// means the record must not already exist (create-only).
	BaseRevision int64 `json:"base_revision,omitempty"`
	// Docs are the whole document parts to write, at most MaxDocParts.
	Docs []DocPart `json:"docs,omitempty"`
	// DeleteDocs removes whole auxiliary document parts as part of the same
	// commit group. The Core removes the canonical file(s) each part owns
	// (for example DocSummary removes summary.md and DocMinutes removes its
	// minutes.json/minutes.md pair) and rolls the removal back with the rest
	// of the group if any write fails. The journaled core triple
	// (DocMeta/DocSegments/DocTranscript) and the CAS-managed DocMeeting book
	// are not deletable through a commit; the Core rejects them.
	DeleteDocs []DocKind `json:"delete_docs,omitempty"`
	// Assets are the bounded assets to store with the commit.
	Assets []AssetPut `json:"assets,omitempty"`
	// ReplaceBooks are CAS whole-book replacements.
	ReplaceBooks []BookPatch `json:"replace_books,omitempty"`
}

// BookPatch replaces one structured book as a whole under CAS. Revision is the
// book's current revision the replacement is based on; Data is the canonical
// book JSON the Core validates and bounds.
type BookPatch struct {
	Book     BookName `json:"book"`
	Revision int64    `json:"revision"`
	Data     []byte   `json:"data"`
}

// CommitReceipt reports the outcome of a Commit.
type CommitReceipt struct {
	DomainID    DomainID   `json:"domain_id"`
	Revision    int64      `json:"revision"`
	Created     bool       `json:"created"`
	Unchanged   bool       `json:"unchanged"`
	Assets      []AssetRef `json:"assets"`
	CommittedAt time.Time  `json:"committed_at"`
}

// Snapshot is an aggregated read of one domain record. Parts are limited to the
// kinds the caller requested; list pages use a metadata-only Snapshot with the
// byte-bearing fields empty.
type Snapshot struct {
	DomainID  DomainID    `json:"domain_id"`
	Revision  int64       `json:"revision"`
	Parts     []DocPart   `json:"parts,omitempty"`
	Assets    []AssetRef  `json:"assets,omitempty"`
	Books     []BookPatch `json:"books,omitempty"`
	UpdatedAt time.Time   `json:"updated_at,omitzero"`
}

// ListQuery pages through domain records. Cursor is the opaque token returned
// by ListPage.Next; empty starts at the newest.
type ListQuery struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// ListPage is one page of record snapshots. Next is the cursor for the next
// page and More says another page exists.
type ListPage struct {
	Items []Snapshot `json:"items,omitempty"`
	Next  string     `json:"next,omitempty"`
	More  bool       `json:"more,omitempty"`
}
