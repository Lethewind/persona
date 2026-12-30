package proto

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Peer Entity Graph (docs/assistant/execution-pools.md):
// Persona Core keeps flat, equal-class entities (live Sessions, peer ResourceEntities, or extension-owned nodes) and
// arbitrary directed/peer EntityLinks between them. Higher-level views and extensions (Kanban boards, project trees,
// review trackers) organize these facts without Core owning project or board concepts.

// EntityRef identifies any peer node in the Core entity graph using "<kind>:<ref>":
//   - "session:<machine>/<session>" (a Core Session)
//   - "resource:<id>"               (a Core ResourceEntity)
//   - "ext:<namespace>/<id>"        (an extension-owned node participating in Core links)
type EntityRef string

// ResourceEntityID is a stable lowercase slug identifying a ResourceEntity.
type ResourceEntityID string

// EntityLinkID is a stable lowercase slug identifying an EntityLink.
type EntityLinkID string

// ResourceEntityKind classifies a peer ResourceEntity.
type ResourceEntityKind string

const (
	ResourceEntityPR     ResourceEntityKind = "pr"
	ResourceEntityIssue  ResourceEntityKind = "issue"
	ResourceEntityDoc    ResourceEntityKind = "doc"
	ResourceEntityBranch ResourceEntityKind = "branch"
	ResourceEntityCommit ResourceEntityKind = "commit"
	ResourceEntityLink   ResourceEntityKind = "link"
	ResourceEntityNote   ResourceEntityKind = "note"
)

// ResourceEntityStatus is where a peer ResourceEntity stands in its own system (a PR's, an issue's, a doc's); empty
// when it has none or nobody said. The set is closed: a write with another value is refused.
type ResourceEntityStatus string

const (
	ResourceEntityOpen   ResourceEntityStatus = "open"
	ResourceEntityDraft  ResourceEntityStatus = "draft"
	ResourceEntityMerged ResourceEntityStatus = "merged"
	ResourceEntityClosed ResourceEntityStatus = "closed"
	ResourceEntityDone   ResourceEntityStatus = "done"
)

// Valid: s is empty or one of the statuses above.
func (s ResourceEntityStatus) Valid() bool {
	switch s {
	case "", ResourceEntityOpen, ResourceEntityDraft, ResourceEntityMerged, ResourceEntityClosed, ResourceEntityDone:
		return true
	}
	return false
}

// EntityLinkRelation classifies a directed/peer relationship From -> To.
type EntityLinkRelation string

const (
	EntityLinkParent     EntityLinkRelation = "parent"
	EntityLinkProduced   EntityLinkRelation = "produced"
	EntityLinkReferences EntityLinkRelation = "references"
	EntityLinkFixes      EntityLinkRelation = "fixes"
	EntityLinkContinues  EntityLinkRelation = "continues"
	EntityLinkRelates    EntityLinkRelation = "relates"
)

// Compiled on first use with the standard library: a contract imports no internal/lazyre (#18475).
var entitySlugPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`) })

// SessionEntityRef builds the canonical EntityRef for a Core Session.
func SessionEntityRef(machine, session string) EntityRef {
	return EntityRef("session:" + strings.TrimSpace(machine) + "/" + strings.TrimSpace(session))
}

// ResourceEntityRef builds the canonical EntityRef for a Core ResourceEntity.
func ResourceEntityRef(id ResourceEntityID) EntityRef {
	return EntityRef("resource:" + strings.TrimSpace(string(id)))
}

// ValidateEntitySlug validates a ResourceEntityID or EntityLinkID slug.
func ValidateEntitySlug(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if !entitySlugPattern().MatchString(s) {
		return "", fmt.Errorf("invalid entity identifier %q", raw)
	}
	return s, nil
}

// ValidateEntityRef checks that ref is a non-empty "<kind>:<value>" peer reference.
func ValidateEntityRef(raw EntityRef) (EntityRef, error) {
	s := strings.TrimSpace(string(raw))
	kind, rest, ok := strings.Cut(s, ":")
	if !ok || strings.TrimSpace(rest) == "" {
		return "", fmt.Errorf("invalid entity ref %q: want <kind>:<ref>", raw)
	}
	switch kind {
	case "session":
		m, sid, hasSlash := strings.Cut(rest, "/")
		if !hasSlash || strings.TrimSpace(m) == "" || strings.TrimSpace(sid) == "" {
			return "", fmt.Errorf("invalid session entity ref %q: want session:<machine>/<session>", raw)
		}
		return SessionEntityRef(m, sid), nil
	case "resource":
		id, err := ValidateEntitySlug(rest)
		if err != nil {
			return "", err
		}
		return ResourceEntityRef(ResourceEntityID(id)), nil
	case "ext":
		ns, id, hasSlash := strings.Cut(rest, "/")
		if !hasSlash || strings.TrimSpace(ns) == "" || strings.TrimSpace(id) == "" {
			return "", fmt.Errorf("invalid extension entity ref %q: want ext:<namespace>/<id>", raw)
		}
		return EntityRef("ext:" + strings.TrimSpace(ns) + "/" + strings.TrimSpace(id)), nil
	default:
		return "", fmt.Errorf("unsupported entity ref kind %q", kind)
	}
}

// ResourceEntity is a peer external or produced resource node (PR/MR, issue, doc, branch, commit, link, note).
type ResourceEntity struct {
	ID      ResourceEntityID     `json:"id"`
	Kind    ResourceEntityKind   `json:"kind"`
	URI     string               `json:"uri,omitempty"`
	Title   string               `json:"title"`
	Status  ResourceEntityStatus `json:"status,omitempty"`
	Summary string               `json:"summary,omitempty"`
	Updated time.Time            `json:"updated,omitzero"`
}

// EntityLink connects any two peer EntityRefs (From --[Relation]--> To).
type EntityLink struct {
	ID       EntityLinkID       `json:"id"`
	From     EntityRef          `json:"from"`
	To       EntityRef          `json:"to"`
	Relation EntityLinkRelation `json:"relation"`
	Note     string             `json:"note,omitempty"`
	Created  time.Time          `json:"created,omitzero"`
	Updated  time.Time          `json:"updated,omitzero"`
}

// EntityLinkDirection is relative to the session being started. An omitted direction points to the peer.
type EntityLinkDirection string

const (
	EntityLinkTo   EntityLinkDirection = "to"
	EntityLinkFrom EntityLinkDirection = "from"
)

func (d EntityLinkDirection) Valid() bool {
	return d == "" || d == EntityLinkTo || d == EntityLinkFrom
}

// EntityLinkInput attaches an initial link when starting a Session (POST /api/v1/sessions).
// Direction "to" (default) creates session -> Peer; Direction "from" creates Peer -> session.
// It names no id: a start only adds links, each under an id the manager mints, and never replaces one that exists.
type EntityLinkInput struct {
	Peer      EntityRef           `json:"peer"`
	Direction EntityLinkDirection `json:"direction,omitempty"`
	Relation  EntityLinkRelation  `json:"relation,omitempty"`
	Note      string              `json:"note,omitempty"`
}

// EntityResourcesView is GET /api/v1/entities/resources.
type EntityResourcesView struct {
	Revision  int64            `json:"revision"`
	Resources []ResourceEntity `json:"resources"`
}

// EntityLinksView is GET /api/v1/entities/links.
type EntityLinksView struct {
	Revision  int64            `json:"revision"`
	Links     []EntityLink     `json:"links"`
	Resources []ResourceEntity `json:"resources"`
}
