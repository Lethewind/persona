// Read-only decoding and projection of the persisted "collab.state" snapshot.
//
// This file is the side-effect-free half of the collaboration state boundary: it parses the exact JSON document the
// concrete engine persists (the same shape as internal/collab.persistedSnapshot) into an in-memory view and answers the
// read questions the Messages tab asks, without constructing an Engine, opening a store, loading a KV value or
// saving anything. The online host still owns the 503/404 contract and keeps starting the real engine; this decoder
// is the proven, differential-tested foundation for a later independent contract change.
//
// Permission semantics are deliberately a pure read of the snapshot: a participant may read a group exactly when the
// group is shared or the participant is a member. Administrative reporting edges and GroupOrgLinks are organization
// relations only and never grant access to a private group (see internal/collab/org.go CanParticipantReadGroup).
package collabport

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collabwire"
)

// readOnlySnapshot is the subset of the persisted "collab.state" JSON document the read projections need. Its tags
// and types are the same declarations as the corresponding fields of the unexported persistedSnapshot in
// internal/collab/store.go; the differential tests in internal/collab decode the real engine-produced bytes through
// both this shape and the engine and prove the projections are identical.
//
// The same document also carries the frozen organization / OKR graph (org_nodes, edges, objectives, key_results,
// group_org_links) and operational sections (turn_outcomes, revoked_permits, budgets). This neutral port deliberately
// does not model them: the org graph is experimental and frozen (internal/collab/org_freeze_test.go forbids any
// package outside collab/collabwire from naming its types), and an organization relation never grants group read
// access. encoding/json still parses the whole document syntactically, so a truncated or structurally invalid snapshot
// fails here; the concrete engine store remains the strict, full-shape typed decoder for the org sections.
type readOnlySnapshot struct {
	Groups        map[collabwire.GroupID]collabwire.Group                                    `json:"groups"`
	Members       map[collabwire.GroupID]map[collabwire.ParticipantID]collabwire.GroupMember `json:"members"`
	Runs          map[collabwire.GroupRunID]collabwire.GroupRun                              `json:"runs"`
	Messages      map[collabwire.GroupID][]collabwire.GroupMessage                           `json:"messages"`
	ReadPositions map[string]int64                                                           `json:"read_positions"`
}

// ReadOnlySnapshot is a decoded collab.state document. It carries no writer, clock or engine: every method is a pure
// projection over the bytes DecodeReadOnlySnapshot accepted. Its fields are unexported so the neutral port adds no
// exported record shape to the shrink-only domain ratchets.
type ReadOnlySnapshot struct {
	snap readOnlySnapshot
}

// DecodeReadOnlySnapshot parses one collab.state document without any side effect. An empty or nil document decodes to
// the empty snapshot (matching the store's empty-state load). A malformed document is rejected, including wrong
// container shapes in the frozen organization/OKR sections; the input bytes are never modified or re-encoded.
//
// The typed projection covers the read-permission/list/search/preview sections. The remaining persisted sections are
// checked only at their top-level JSON container kind because the neutral port must not name the frozen org/OKR graph
// types (internal/collab/org_freeze_test.go); the concrete engine store remains the authoritative value-level decoder
// for those sections. The differential tests prove the two decoders agree on the engine-produced document and on the
// malformed/container-corrupt documents exercised there.
func DecodeReadOnlySnapshot(raw []byte) (*ReadOnlySnapshot, error) {
	var snap readOnlySnapshot
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &snap); err != nil {
			return nil, fmt.Errorf("collab: decode read-only snapshot: %w", err)
		}
		if err := validateReadOnlyOtherSections(raw); err != nil {
			return nil, err
		}
	}
	// Mirror the loader's one in-memory normalization (legacy NUL read-position keys -> U+001F) so read positions match
	// the engine after its load migration. This rewrites only the decoded copy; the caller's bytes stay untouched.
	migrateReadOnlyReadPositionKeys(&snap)
	return &ReadOnlySnapshot{snap: snap}, nil
}

// validateReadOnlyOtherSections checks the top-level JSON container kind of every persisted section this port does
// not project, so a structurally wrong snapshot is rejected rather than silently ignored. It names no frozen domain
// type: each section is checked against the JSON container the concrete persistedSnapshot declares.
func validateReadOnlyOtherSections(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		// A non-object top-level value is already reported by the typed decode above; keep this a no-op here.
		return nil
	}
	objectSections := []string{
		"turn_outcomes", "org_nodes", "edges", "objectives", "key_results",
		"revoked_permits", "budgets",
	}
	arraySections := []string{"group_org_links", "todo_links", "revoked_permit_order"}
	for _, key := range objectSections {
		v, ok := top[key]
		if !ok || len(bytes.TrimSpace(v)) == 0 || string(bytes.TrimSpace(v)) == "null" {
			continue
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(v, &obj); err != nil {
			return fmt.Errorf("collab: read-only snapshot section %q must be an object: %w", key, err)
		}
	}
	for _, key := range arraySections {
		v, ok := top[key]
		if !ok || len(bytes.TrimSpace(v)) == 0 || string(bytes.TrimSpace(v)) == "null" {
			continue
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(v, &arr); err != nil {
			return fmt.Errorf("collab: read-only snapshot section %q must be an array: %w", key, err)
		}
	}
	if v, ok := top["seq_high_water"]; ok && len(bytes.TrimSpace(v)) > 0 && string(bytes.TrimSpace(v)) != "null" {
		var high uint64
		if err := json.Unmarshal(v, &high); err != nil {
			return fmt.Errorf("collab: read-only snapshot section seq_high_water must be a number: %w", err)
		}
	}
	return nil
}

// readPosKeySep is the current read-position key separator (U+001F); see internal/collab/store.go.
const readOnlyPosKeySep = "\x1f"

// legacyReadOnlyPosKeySep is the pre-#31820 NUL separator.
const legacyReadOnlyPosKeySep = "\x00"

func migrateReadOnlyReadPositionKeys(snap *readOnlySnapshot) {
	for legacyKey, pos := range snap.ReadPositions {
		if !strings.Contains(legacyKey, legacyReadOnlyPosKeySep) {
			continue
		}
		newKey := strings.ReplaceAll(legacyKey, legacyReadOnlyPosKeySep, readOnlyPosKeySep)
		if existing := snap.ReadPositions[newKey]; existing > pos {
			pos = existing
		}
		delete(snap.ReadPositions, legacyKey)
		snap.ReadPositions[newKey] = pos
	}
}

// CanParticipantReadGroup is the pure read of Engine.CanParticipantReadGroup (internal/collab/org.go): a shared group
// is readable by anyone; a private group only by a member. A missing group is not readable. Organization nodes,
// reporting edges and group-org links are never consulted, so an org relation alone does not authorize access.
func (s *ReadOnlySnapshot) CanParticipantReadGroup(participantID collabwire.ParticipantID, groupID collabwire.GroupID) bool {
	g, ok := s.snap.Groups[groupID]
	if !ok {
		return false
	}
	if g.Visibility == collabwire.GroupVisibilityShared {
		return true
	}
	_, isMember := s.snap.Members[groupID][participantID]
	return isMember
}

// VisibleGroups projects the groups the participant may read, in the same order as MessagingAdapter.visibleGroups
// (updated-at descending, id ascending). When pinnedOnly is set, only pinned groups are kept. The result is nil when
// nothing is visible, matching the adapter's accumulator.
func (s *ReadOnlySnapshot) VisibleGroups(ownerID collabwire.ParticipantID, pinnedOnly bool) []collabwire.Group {
	var out []collabwire.Group
	for _, g := range s.snap.Groups {
		if pinnedOnly && !g.Pinned {
			continue
		}
		if !s.CanParticipantReadGroup(ownerID, g.ID) {
			continue
		}
		out = append(out, g)
	}
	slices.SortFunc(out, func(x, y collabwire.Group) int {
		if !x.UpdatedAt.Equal(y.UpdatedAt) {
			if x.UpdatedAt.After(y.UpdatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(string(x.ID), string(y.ID))
	})
	return out
}

// Conversations projects one page of conversations exactly as MessagingAdapter.Conversations does, including the
// default page size (60), the 1..100 clamp, cursor semantics and the next-cursor rule.
func (s *ReadOnlySnapshot) Conversations(ownerID collabwire.ParticipantID, account, cursor string, limit int) wire.MessagingConversationPage {
	groups := s.VisibleGroups(ownerID, false)
	if limit <= 0 || limit > 100 {
		limit = 60
	}
	startIdx := 0
	if cursor != "" {
		for i, g := range groups {
			if string(g.ID) == cursor {
				startIdx = i + 1
				break
			}
		}
	}
	if startIdx > len(groups) {
		startIdx = len(groups)
	}
	endIdx := min(len(groups), startIdx+limit)
	slice := groups[startIdx:endIdx]

	convs := make([]wire.MessagingConversation, 0, len(slice))
	for _, g := range slice {
		convs = append(convs, s.ProjectConversation(ownerID, g))
	}
	var nextCursor string
	if endIdx < len(groups) && len(slice) > 0 {
		nextCursor = string(slice[len(slice)-1].ID)
	}
	return wire.MessagingConversationPage{
		Account:       account,
		Conversations: convs,
		NextCursor:    nextCursor,
	}
}

// PinnedConversations projects every visible pinned conversation, matching MessagingAdapter.Pinned.
func (s *ReadOnlySnapshot) PinnedConversations(ownerID collabwire.ParticipantID, account string) wire.MessagingConversationPage {
	groups := s.VisibleGroups(ownerID, true)
	convs := make([]wire.MessagingConversation, 0, len(groups))
	for _, g := range groups {
		convs = append(convs, s.ProjectConversation(ownerID, g))
	}
	return wire.MessagingConversationPage{Account: account, Conversations: convs}
}

// Members projects the @-mention member list (the only collab read "search": GET conversations/{id}/members?q=).
// It returns ok=false when the group is absent or the participant cannot read it, which the engine maps to not-found.
// The query is a case-insensitive substring over display name and participant id; limit defaults to 100 and clamps to
// 200. Member order is joined-at ascending then participant id ascending, matching the store's ListMembers.
func (s *ReadOnlySnapshot) Members(ownerID collabwire.ParticipantID, groupID collabwire.GroupID, query string, limit int) (wire.MessagingMembers, bool) {
	if _, ok := s.snap.Groups[groupID]; !ok {
		return wire.MessagingMembers{}, false
	}
	if !s.CanParticipantReadGroup(ownerID, groupID) {
		return wire.MessagingMembers{}, false
	}
	members := s.sortedMembers(groupID)
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q := strings.ToLower(strings.TrimSpace(query))
	people := make([]wire.MessagingPerson, 0, len(members))
	for _, m := range members {
		if q != "" &&
			!strings.Contains(strings.ToLower(m.DisplayName), q) &&
			!strings.Contains(strings.ToLower(string(m.ParticipantID)), q) {
			continue
		}
		people = append(people, wire.MessagingPerson{
			ID:     string(m.ParticipantID),
			Name:   m.DisplayName,
			Avatar: m.Avatar,
			Kind:   readOnlyPersonKind(m.Kind),
		})
		if len(people) >= limit {
			break
		}
	}
	return wire.MessagingMembers{Members: people}, true
}

// sortedMembers returns a group's members in the store's ListMembers order.
func (s *ReadOnlySnapshot) sortedMembers(groupID collabwire.GroupID) []collabwire.GroupMember {
	byGroup := s.snap.Members[groupID]
	out := make([]collabwire.GroupMember, 0, len(byGroup))
	for _, m := range byGroup {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b collabwire.GroupMember) int {
		if !a.JoinedAt.Equal(b.JoinedAt) {
			if a.JoinedAt.Before(b.JoinedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(string(a.ParticipantID), string(b.ParticipantID))
	})
	return out
}

// ReadAllMessages returns a group's messages in stored ascending-position order, the same order the engine's
// listAllMessages reconstructs through its paginated store reads.
func (s *ReadOnlySnapshot) ReadAllMessages(groupID collabwire.GroupID) []collabwire.GroupMessage {
	log := s.snap.Messages[groupID]
	out := make([]collabwire.GroupMessage, len(log))
	copy(out, log)
	return out
}

// ReadPosition returns the owner's read position for a group using the current key separator.
func (s *ReadOnlySnapshot) ReadPosition(ownerID collabwire.ParticipantID, groupID collabwire.GroupID) int64 {
	return s.snap.ReadPositions[string(groupID)+readOnlyPosKeySep+string(ownerID)]
}

// ProjectConversation is the pure projection of MessagingAdapter.projectConversation: unread/mention counts, the
// latest non-takeover preview with active-run prefix, truncation and the read position. It is exported for the
// differential tests and for the future read-only host.
func (s *ReadOnlySnapshot) ProjectConversation(ownerID collabwire.ParticipantID, g collabwire.Group) wire.MessagingConversation {
	msgs := s.ReadAllMessages(g.ID)
	readPos := s.ReadPosition(ownerID, g.ID)
	unread := 0
	mentioned := false
	var mentionPos string
	for _, m := range msgs {
		if m.ReturnedAfterTakeover {
			continue
		}
		if m.Position > readPos && m.SenderID != ownerID {
			unread++
			if slices.Contains(m.Mentions, ownerID) {
				mentioned = true
				mentionPos = strconv.FormatInt(m.Position, 10)
			}
		}
	}

	preview := g.Topic
	var previewSender string
	previewMine := false
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ReturnedAfterTakeover {
			continue
		}
		preview = msgs[i].Text
		previewSender = msgs[i].SenderName
		previewMine = msgs[i].SenderID == ownerID
		break
	}
	if preview == "" {
		preview = "No messages yet"
	}

	if g.ActiveRunID != "" {
		if run, found := s.snap.Runs[g.ActiveRunID]; found {
			switch {
			case run.Status == collabwire.GroupRunStatusWaitingDecision:
				preview = "[Waiting decision] " + preview
			case run.ActiveTurn != nil:
				preview = fmt.Sprintf("[Speaking: %s] %s", run.ActiveTurn.SpeakerID, preview)
			}
		}
	}
	preview = truncateReadOnlyRunes(preview, 1900)

	conv := wire.MessagingConversation{
		ID:              string(g.ID),
		Name:            g.Name,
		Kind:            wire.MessagingConversationKindGroup,
		Unread:          unread,
		Mentioned:       mentioned,
		Muted:           g.Muted,
		Pinned:          g.Pinned,
		Preview:         preview,
		PreviewSender:   previewSender,
		PreviewMine:     previewMine,
		UpdatedAt:       g.UpdatedAt,
		MentionPosition: mentionPos,
	}
	if readPos > 0 {
		conv.ReadPosition = strconv.FormatInt(readPos, 10)
	}
	return conv
}

// readOnlyPersonKind maps a collab participant kind to the wire person kind, matching personKindForParticipant.
// Human participants are "user"; every other kind is "bot".
func readOnlyPersonKind(k collabwire.ParticipantKind) string {
	if k == collabwire.ParticipantKindHuman {
		return "user"
	}
	return "bot"
}

// truncateReadOnlyRunes trims surrounding space and truncates to at most maxRunes runes, matching truncateRunes.
func truncateReadOnlyRunes(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes])
}
