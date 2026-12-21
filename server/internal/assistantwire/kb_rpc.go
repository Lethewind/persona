package assistantwire

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Extension-facing knowledge-base calls. The hub checks the extension's granted scope before forwarding these.
const (
	MethodKBList   = "kb.list"
	MethodKBGet    = "kb.get"
	MethodKBDay    = "kb.day"
	MethodKBSearch = "kb.search"
	MethodKBUpdate = "kb.update"
	// MethodKBRecent lists what came in from every source since a time, newest first (#6100).
	MethodKBRecent = "kb.recent"
	// MethodKBExtensionUpdate is how the manager hands the assistant an extension's kb.update: with the extension's
	// id, which the extension cannot set (KBExtensionUpdate). Not on the extensions' allowlist.
	MethodKBExtensionUpdate = "kb.extension_update"
	// MethodKBExtensionDay adds sent provenance after the extension manager checks sent.read.
	MethodKBExtensionDay        = "kb.extension_day"
	MethodKBProviderCheckpoint  = "kb.provider_import_checkpoint"
	MethodKBProviderSentMarkers = "kb.provider_sent_markers"
	// MethodKBBodylessItems lists stored knowledge-base items that have a URL but no body content yet (internal
	// manager-to-assistant read used to backfill link-only stubs; not on the extensions' allowlist).
	MethodKBBodylessItems = "kb.bodyless_items"
	// CodeKBConflict: an extension's kb.update touches fields the user or another extension holds; data is
	// KBConflict.
	CodeKBConflict = "conflict"
)

// KBEntityKind is a knowledge-base entity kind accepted by the KB RPC contract.
// Unknown values remain representable so a newer peer's kind can make a lossless wire round trip.
type KBEntityKind string

// Valid reports whether k is an entity kind this version accepts.
func (k KBEntityKind) Valid() bool {
	switch k {
	case "projects", "chats", "people", "docs", "meetings", "events", "recordings", "topics":
		return true
	}
	return false
}

// String returns the kind as it is on the wire.
func (k KBEntityKind) String() string { return string(k) }

// KBEntityID identifies one knowledge-base entity. It is opaque and never parsed.
type KBEntityID string

// String returns the ID as it is on the wire.
func (id KBEntityID) String() string { return string(id) }

// A topic's organizing batch, the user's to confirm, reject or undo, and the user's list of every batch (the
// assistant's kb_routes.go, docs/assistant/knowledge.md "Organizing topics").
func init() {
	Routes = append(Routes, "PUT /api/v1/kb/topics/{id}/organizing", "GET /api/v1/kb-organizing")
}

// The organizing switch with its limits, the user's to read and change (the assistant's kb_organizing_settings.go,
// docs/assistant/knowledge.md "Daily tidying of topics (Labs)"). The central Routes literal in bus.go takes no new name,
// so they are appended here, from the domain's own file.
func init() {
	Routes = append(Routes, "GET /api/v1/kb/organizing/settings", "PUT /api/v1/kb/organizing/settings")
}

var (
	KBListMethod            = buswire.Method[KBListParams, KBListResult]{Name: MethodKBList}
	KBRecentMethod          = buswire.Method[KBRecentParams, KBRecentResult]{Name: MethodKBRecent}
	KBGetMethod             = buswire.Method[KBGetParams, KBGetResult]{Name: MethodKBGet}
	KBDayMethod             = buswire.Method[KBDayParams, KBDayResult]{Name: MethodKBDay}
	KBExtensionDayMethod    = buswire.Method[KBDayParams, KBDayResult]{Name: MethodKBExtensionDay}
	KBSearchMethod          = buswire.Method[KBSearchParams, KBSearchResult]{Name: MethodKBSearch}
	KBUpdateMethod          = buswire.Method[KBUpdateParams, KBUpdateResult]{Name: MethodKBUpdate}
	KBExtensionUpdateMethod = buswire.Method[KBExtensionUpdate, KBUpdateResult]{Name: MethodKBExtensionUpdate}

	KBProviderCheckpointMethod  = buswire.Method[KBProviderRequest, wire.KBImportCheckpointResult]{Name: MethodKBProviderCheckpoint}
	KBProviderSentMarkersMethod = buswire.Method[KBProviderRequest, wire.KBSentMarkersResult]{Name: MethodKBProviderSentMarkers}
	KBBodylessItemsMethod       = buswire.Method[KBBodylessItemsParams, KBBodylessItemsResult]{Name: MethodKBBodylessItems}
)

// KBProviderRequest is the manager's authenticated installation and its bounded query.
// InstalledAt identifies the installation across process restarts and upgrades.
type KBProviderRequest struct {
	Extension   wireids.ExtensionID `json:"extension"`
	StorageID   wireids.ExtensionID `json:"storage_id"`
	InstalledAt string              `json:"installed_at"`
	Params      KBImportQuery       `json:"params"`
}

// KBImportQuery holds the only selectors forwarded from the SDK: kb.sent_markers' params as the schema has them
// (KBSentMarkersParams: day and approval always there). A checkpoint takes an empty object and forwards the zero query;
// a marker page must supply a day and its approval.
type KBImportQuery struct {
	Day      string `json:"day"`
	Approval string `json:"approval"`
	After    int    `json:"after,omitempty"`
}

// KBExtensionUpdate is an extension's kb.update params as it sent them, and who it is.
type KBExtensionUpdate struct {
	StorageID wireids.ExtensionID `json:"storage_id,omitempty"`
	Extension string              `json:"extension"`
	Params    json.RawMessage     `json:"params"`
}

func (x KBExtensionUpdate) StorageKey() string {
	if x.StorageID != "" {
		return x.StorageID.String()
	}
	return x.Extension
}

// KBConflict is the data of a conflict error: field → its holder ("user" or "ext:<id>"); fields of a linked entity
// are "<kind>/<id>.<field>".
type KBConflict struct {
	Owners map[string]string `json:"owners"`
}

type KBListParams struct {
	BodyState       []string     `json:"body_state,omitempty"`
	IncludeUntitled bool         `json:"include_untitled,omitempty"`
	Kind            KBEntityKind `json:"kind,omitempty"`
	Tag             string       `json:"tag,omitempty"`
	Limit           int          `json:"limit,omitempty"`  // default 30, at most 200; bodyless_only defaults to 500 and allows 2000
	Offset          int          `json:"offset,omitempty"` // default 0; pages reflect the current ranking, without a snapshot
	Since           string       `json:"since,omitempty"`  // RFC 3339: only entities updated at or after it
	BodylessOnly    bool         `json:"bodyless_only,omitempty"`
	ObservedSince   string       `json:"observed_since,omitempty"` // RFC 3339: inclusive lower bound on max(event/update time, first seen)
	ExcludeSource   string       `json:"exclude_source,omitempty"` // bodyless_only: optional source id to skip
}

type KBListResult struct {
	Items        []kbwire.Entry `json:"items"`
	Tags         []string       `json:"tags"`
	Total        int            `json:"total"`
	NextOffset   *int           `json:"next_offset,omitempty"`
	BodylessOnly bool           `json:"bodyless_only,omitempty"`
}

type KBRecentParams struct {
	Since      string   `json:"since"`                 // RFC 3339, required
	Until      string   `json:"until,omitempty"`       // RFC 3339: before it; none is now
	Kinds      []string `json:"kinds,omitempty"`       // default chats, docs, meetings, events, recordings
	Limit      int      `json:"limit,omitempty"`       // default 50, at most 200
	Offset     int      `json:"offset,omitempty"`      // default 0
	ByModified bool     `json:"by_modified,omitempty"` // filter and sort by ModifiedAt (falling back to Updated)
}

type KBRecentResult struct {
	Items      []kbwire.Entry `json:"items"`
	Total      int            `json:"total"`
	NextOffset *int           `json:"next_offset,omitempty"`
}

type KBGetParams struct {
	Kind        KBEntityKind   `json:"kind"`
	ID          KBEntityID     `json:"id,omitempty"`
	IDs         []wire.KBDocID `json:"ids,omitempty"`
	IncludeBody bool           `json:"include_body,omitempty"`
	RecentChars *int           `json:"recent_chars,omitempty"` // default 12000; 0 omits recent messages; at most 20000
}

// Validate distinguishes a single entity from an ordered document batch.
func (p *KBGetParams) Validate() string {
	if p.IDs != nil {
		if p.Kind != "docs" || p.ID != "" || p.RecentChars != nil || len(p.IDs) == 0 || len(p.IDs) > 32 {
			return "expected docs with 1 to 32 ids and no id or recent_chars"
		}
		for _, id := range p.IDs {
			if strings.TrimSpace(string(id)) == "" || utf8.RuneCountInString(string(id)) > 256 {
				return "each document id must have 1 to 256 characters"
			}
		}
		return ""
	}
	if !p.Kind.Valid() || strings.TrimSpace(p.ID.String()) == "" {
		return "kind and id are required"
	}
	if p.IncludeBody {
		return "include_body requires ids"
	}
	if p.RecentChars == nil {
		n := 12000
		p.RecentChars = &n
	}
	if *p.RecentChars < 0 || *p.RecentChars > 20000 {
		return "recent_chars must be between 0 and 20000"
	}
	return ""
}

type KBGetDocument = wire.KBGetDocument
type KBDocID = wire.KBDocID

type KBGetResult struct {
	Detail    *kbwire.Detail       `json:"detail"`
	Documents []wire.KBGetDocument `json:"documents,omitempty"`
}

type KBDayParams struct {
	ID  KBEntityID `json:"id"`
	Day string     `json:"day"` // YYYY-MM-DD in the knowledge base's time zone
}

type KBDayResult struct {
	SentOrigin string              `json:"sent_origin"` // available, missing_scope, or unavailable
	Day        string              `json:"day"`
	Messages   []kbwire.DayMessage `json:"messages"` // n is the first source-file line, 1-based
	Prev       string              `json:"prev"`
	Next       string              `json:"next"`
}

type KBSearchParams struct {
	Query    string `json:"query"`
	Messages *bool  `json:"messages,omitempty"` // default true
	Limit    int    `json:"limit,omitempty"`    // default 40, at most 200
}

type KBSearchResult struct {
	Hits []kbwire.Hit `json:"hits"`
}

type KBUpdateParams struct {
	Kind KBEntityKind `json:"kind"`
	ID   KBEntityID   `json:"id"`
	kbwire.Update
	// TopicOrganize (topics only): an organizing pass's edits of the topic and how they apply (kbwire.TopicOrganize).
	kbwire.TopicOrganize
	// Evidence: what the written values rest on, kept as the provenance of the fields this write holds (at most 20).
	Evidence []kbwire.Evidence `json:"evidence,omitempty"`
	// Unlock: fields this extension holds that it hands back to the built-in pipeline (unlocking pinned clears it).
	Unlock []string `json:"unlock,omitempty"`
}

type KBUpdateResult struct {
	ID KBEntityID `json:"id"`
	// Before: the previous value of each field the update wrote (null when unset; summary is the old text, profile the
	// extension's own profile before), for undo.
	Before map[string]json.RawMessage `json:"before,omitempty"`
	// Ignored: fields the update carried that its kind does not use, not applied, each with why.
	Ignored []kbwire.IgnoredField `json:"ignored,omitempty"`
	// Organize: what an organizing call on a topic did, edit by edit.
	Organize *kbwire.TopicOrganizeResult `json:"organize,omitempty"`
}

// KBBodylessItemsParams asks for stored items carrying a URL without body content.
type KBBodylessItemsParams struct {
	Kinds         []KBEntityKind `json:"kinds,omitempty"`          // default: docs, meetings
	ExcludeSource string         `json:"exclude_source,omitempty"` // optional connector/source id to skip
	Limit         int            `json:"limit,omitempty"`          // default 500, at most 2000
	ObservedSince string         `json:"observed_since,omitempty"` // optional RFC 3339 inclusive lower bound on max(event/update time, first seen)
}

// KBBodylessItem is one link-only knowledge-base item returned by kb.bodyless_items.
type KBBodylessItem struct {
	Kind   KBEntityKind `json:"kind"`
	ID     KBEntityID   `json:"id"`
	Source string       `json:"source,omitempty"`
	URL    string       `json:"url"`
	At     string       `json:"at,omitempty"`   // RFC 3339 UTC when known
	Seen   string       `json:"seen,omitempty"` // first discovery in the KB, RFC 3339 UTC when known
}

// KBBodylessItemsResult is kb.bodyless_items' answer.
type KBBodylessItemsResult struct {
	Items []KBBodylessItem `json:"items"`
}
