package kbwire

import "time"

// Item is a document, meeting or calendar event as a connector hands it over (connectors.items, docs/extensions/connectors.md):
// the same JSON as the knowledge base's own item (kb.Item), which adds what only the store keeps.
type Item struct {
	Kind     string    `json:"kind"`             // docs | meetings | events
	Source   string    `json:"source,omitempty"` // the collector replaces this with its trusted connector ID
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	URL      string    `json:"url,omitempty"`
	At       time.Time `json:"at,omitempty"`
	EndAt    time.Time `json:"end_at,omitzero"`
	Where    string    `json:"where,omitempty"` // where it came from (a chat id, "calendar"…)
	Projects []string  `json:"projects,omitempty"`
	Note     string    `json:"note,omitempty"`
	Seen     time.Time `json:"seen"` // ingestion assigns first discovery and preserves it on updates
	// Signals are why the item concerns the owner, as far as the source can tell (Signal*): the knowledge base's
	// selection decides by them which documents it keeps. A source that cannot tell one leaves it out.
	Signals []string `json:"signals,omitempty"`
	// The fields below are optional and only some sources set them (the Lark user sync, internal/larksyncwire); an
	// item without them is kept exactly as before.
	//
	// CanonicalKey is the content's identity across sources ("feishu_doc:<obj_token>"): two sources handing over the
	// same key are one item, kept once, with both in Sources.
	CanonicalKey string `json:"canonical_key,omitempty"`
	// Aliases are other IDs the same content is stored under by other sources (a wiki node token).
	Aliases []string `json:"aliases,omitempty"`
	// Revision only grows: an item handed over with a lower revision than the stored one does not replace it.
	Revision int64  `json:"revision,omitempty"`
	BodyHash string `json:"body_hash,omitempty"`
	// BodyState describes availability separately from sync freshness. Older sources omit it.
	BodyState           string    `json:"body_state,omitempty"`
	BodyBytes           int       `json:"body_bytes,omitempty"`
	BodyFetchedAt       time.Time `json:"body_fetched_at,omitzero"`
	BodySourceUpdatedAt time.Time `json:"body_source_updated_at,omitzero"`
	// Content is the document text or meeting transcript, bounded by the source.
	Content string `json:"content,omitempty"`
	// Summary is the document's summary, kb.get's summary for it (a controlled document's, kb.put_doc).
	Summary string `json:"summary,omitempty"`
	// Category is the document's information category, a lowercase slug (NormalizeCategory); one of
	// SensitiveCategoryNames makes it sensitive whatever Sensitive says.
	Category string `json:"category,omitempty"`
	// Sensitive: the document carries sensitive information, and reads follow sensitive-information gating.
	Sensitive bool `json:"sensitive,omitempty"`
	// ModifiedAt is when the content last changed at the source (kb.recent's by_modified).
	ModifiedAt time.Time `json:"modified_at,omitzero"`
	// Writer is the store's: the owner of a controlled document (kb.put_doc). A connector's is ignored.
	Writer *DocWriter `json:"writer,omitempty"`
	// Sources are every place the content was read from.
	Sources []SourceRef `json:"sources,omitempty"`
	Tagging
}

func (it Item) Stale() bool {
	source := it.BodySourceUpdatedAt
	if source.IsZero() {
		source = it.ModifiedAt
	}
	return !it.BodyFetchedAt.IsZero() && !source.IsZero() && it.BodyFetchedAt.Before(source)
}

func (it Item) MetadataOnly() bool {
	if it.BodyState != "" {
		return it.BodyState != BodyComplete || it.Content == "" && it.BodyBytes == 0
	}
	return it.Content == "" && (it.Kind == "docs" || it.Kind == "meetings")
}

// SourceRef is one place a piece of content was read from: a channel (the connector or source name), the binding
// within it (a Lark user sync binding key, "" for a single-account source), how it was found and when.
type SourceRef struct {
	Channel string    `json:"channel"`
	Binding string    `json:"binding,omitempty"`
	Account string    `json:"account,omitempty"`
	Entry   string    `json:"entry,omitempty"`
	SeenAt  time.Time `json:"seen_at,omitzero"`
}

// What a source can tell about a document and the owner (Item.Signals).
const (
	SignalMentions        = "mentions"         // the document mentions the owner
	SignalCommentMentions = "comment_mentions" // a comment or reply on it mentions the owner
	SignalAuthored        = "authored"         // the owner owns it
	SignalViewed          = "viewed"           // the owner opened it recently
)

// Signals are every signal an item may carry, in the selection's default order.
var Signals = []string{SignalMentions, SignalCommentMentions, SignalAuthored, SignalViewed}

// CanonicalSignals is a source's signals as the knowledge base keeps them: each known one once, in Signals' order, and
// nil for none. A source may list them in any order or repeat one; an unknown one is left out.
func CanonicalSignals(in []string) []string {
	var out []string
	for _, s := range Signals {
		for _, v := range in {
			if v == s {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

// Tagging is how an entity is tagged, as the knowledge base writes it into the entity's metadata.
type Tagging struct {
	Importance string   `json:"importance,omitempty"` // P0 (critical) … P3 (ignorable)
	Relevance  int      `json:"relevance"`            // 0–100: how much it concerns the owner
	Tags       []string `json:"tags,omitempty"`
	// SensitiveCategories holds add-only sensitive information categories attached to this entity by policy inspection.
	// Stored separately from user-editable Tags so tag edits cannot erase sensitivity and tag filters do not index it.
	SensitiveCategories []string  `json:"sensitive_categories,omitempty"`
	Locked              bool      `json:"locked,omitempty"`
	TaggedAt            time.Time `json:"tagged_at,omitempty"`
	// Pinned contains confirmed facts; pipeline writes cannot replace or clear it.
	Pinned string `json:"pinned,omitempty"`
	// LockedFields names update fields that automatic writes must preserve.
	LockedFields []string `json:"locked_fields,omitempty"`
	// Provenance says which extension holds a locked field and what it based the value on; a locked field without
	// an entry is the user's (docs/assistant/knowledge.md "Extensions organizing the knowledge base").
	Provenance map[string]Provenance `json:"provenance,omitempty"`
	// Excluded: the links the user removed by hand, by list ("people", "chats", "projects", "items"), which automatic
	// writes leave out (docs/assistant/knowledge.md "Removed links").
	Excluded map[string][]string `json:"excluded,omitempty"`
	// Persisted: the knowledge base read this from an entity's stored metadata. Set by the store only; never on the
	// wire and never in a file.
	Persisted bool `json:"-"`
}

// Provenance is who last wrote a locked field and from what.
type Provenance struct {
	By       string     `json:"by"` // "ext:<extension id>"
	At       time.Time  `json:"at"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Evidence points at the source a written value rests on: a chat's day file and, optionally, its line (kb.day's n).
type Evidence struct {
	Chat string `json:"chat"`
	Day  string `json:"day"`         // YYYY-MM-DD in the knowledge base's time zone
	N    int    `json:"n,omitempty"` // 1-based line in that day's file
	Note string `json:"note,omitempty"`
}
