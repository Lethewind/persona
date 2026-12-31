package proto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

// AssistantEntryID names one ledger entry (#15397). Opaque: never parsed.
type AssistantEntryID string

// AssistantEntryExtID is the reserved per-publisher idempotency key of an
// entry; H1a exposes no write RPC (#15397). Opaque: never parsed.
type AssistantEntryExtID string

// AssistantEntryCardID names the card an entry's source quotes (#15397).
// Opaque: never parsed.
type AssistantEntryCardID string

// AssistantEntryStatus is the lifecycle of one ledger entry. The empty value
// in AssistantEntriesParams means "everything still active"; All is a list
// filter only and is never stored on an entry (#15397, #18363).
type AssistantEntryStatus string

const (
	AssistantEntryStatusActive     AssistantEntryStatus = "active"
	AssistantEntryStatusSuperseded AssistantEntryStatus = "superseded"
	AssistantEntryStatusExpired    AssistantEntryStatus = "expired"
	AssistantEntryStatusWrong      AssistantEntryStatus = "wrong"
	// AssistantEntryStatusAll asks a list for entries of every status,
	// expired ones included. It never appears on a stored entry.
	AssistantEntryStatusAll AssistantEntryStatus = "all"
)

// Valid reports whether s names a defined ledger status, the list filter All
// included. Unknown strings still decode and re-encode unchanged: Valid only
// classifies, it never rejects.
func (s AssistantEntryStatus) Valid() bool {
	switch s {
	case AssistantEntryStatusActive, AssistantEntryStatusSuperseded, AssistantEntryStatusExpired,
		AssistantEntryStatusWrong, AssistantEntryStatusAll:
		return true
	}
	return false
}

// AssistantEntryType is the kind of fact one ledger entry records. The empty
// value in AssistantEntriesParams leaves the filter unset (#15397, #18363).
type AssistantEntryType string

const (
	AssistantEntryTypeFact       AssistantEntryType = "fact"
	AssistantEntryTypePreference AssistantEntryType = "preference"
	AssistantEntryTypeRule       AssistantEntryType = "rule"
	AssistantEntryTypeDecision   AssistantEntryType = "decision"
)

// Valid reports whether t names a defined entry type. Unknown strings still
// decode and re-encode unchanged: Valid only classifies, it never rejects.
func (t AssistantEntryType) Valid() bool {
	switch t {
	case AssistantEntryTypeFact, AssistantEntryTypePreference, AssistantEntryTypeRule, AssistantEntryTypeDecision:
		return true
	}
	return false
}

// AssistantEntrySource reserves message, card and repository pointers for later quote verification.
type AssistantEntrySource struct {
	Machine string               `json:"machine"`
	Session string               `json:"session"`
	Message string               `json:"msg_uuid,omitempty"`
	Card    AssistantEntryCardID `json:"card_id,omitempty"`
	File    string               `json:"file,omitempty"`
	Line    int                  `json:"line,omitempty"`
	// UI names the extension whose app screen the owner wrote the entry on (a managed rulebook's owner write).
	UI string `json:"ui,omitempty"`
}

// RulebookTagPrefix is the tag every managed rulebook entry carries, "rulebook:<slug>", mirrored from Rule.Rulebook so
// the ledger's tag filter (and its jsonb index) finds a rulebook's entries.
const RulebookTagPrefix = "rulebook:"

// FactbookTagPrefix is the tag every managed factbook entry carries, "factbook:<book>", mirrored from Fact.Book so the
// ledger's tag filter finds a managed factbook's entries exactly as it does for rulebooks.
const FactbookTagPrefix = "factbook:"

// AssistantFactKind is the extension-defined category of one managed fact entry (the wire field "kind"). The hub keeps
// it opaque: the managed factbook contract is a generic mirror envelope and the hub holds no fact ontology or closed
// set of categories, so the value stays a length-bounded string and unknown kinds decode and re-encode unchanged.
type AssistantFactKind string

// AssistantFactValidTime is the optional validity-time block of a managed fact entry ("vt"). Every field is a bounded
// string: f/t are open or closed interval endpoints (YYYY, YYYY-MM or YYYY-MM-DD), p the precision (day, month, year
// or unknown) and b the time basis (stated, event, calendar or observed). The hub stores and mirrors the block without
// interpreting it; the owning extension owns the time semantics.
type AssistantFactValidTime struct {
	F string `json:"f,omitempty"`
	T string `json:"t,omitempty"`
	P string `json:"p,omitempty"`
	B string `json:"b,omitempty"`
}

// AssistantFactEntry is the structured part of a managed factbook entry (type "fact"): one slot of one owner-established
// managed factbook, mirrored from an extension's own fact log. The JSON names are the extensions' contract
// (assistant.schema.json). All fields are length-bounded strings (or the nested vt block); the hub validates shape and
// the book's authorization, never the fact's meaning.
type AssistantFactEntry struct {
	// Book is the managed factbook slug the owner set up (assistant setting assistant.factbooks); required and slug-shaped.
	Book string `json:"book"`
	// Slot is the stable slot key within the book (for example a namespaced subject/predicate key).
	Slot string `json:"slot,omitempty"`
	// Kind is the extension-defined fact category.
	Kind AssistantFactKind `json:"kind,omitempty"`
	// Value is the slot's current or event value as the extension publishes it.
	Value string `json:"value,omitempty"`
	// Qual is the optional qualification or qualifier that scopes the value.
	Qual string `json:"qual,omitempty"`
	// VT is the optional validity-time block.
	VT *AssistantFactValidTime `json:"vt,omitempty"`
	// Ch is the optional channel marker (how the fact was observed).
	Ch string `json:"ch,omitempty"`
	// Fp is the event fingerprint / deduplication key of an append-only fact event.
	Fp string `json:"fp,omitempty"`
	// Schema is the optional version marker of the fact sub-structure.
	Schema string `json:"schema,omitempty"`
}

// AssistantEntryRule is the structured part of a managed rulebook entry (type "rule"): which rulebook, its stable key,
// its group and how it is ordered and shown. The JSON names are the extensions' contract (assistant.schema.json).
type AssistantEntryRule struct {
	Rulebook       string `json:"rulebook"`
	Key            string `json:"key"`
	Group          string `json:"group"`
	Priority       int    `json:"priority,omitempty"`
	CompactText    string `json:"compact_text,omitempty"`
	ReviewBy       string `json:"review_by,omitempty"`
	UntilCondition string `json:"until_condition,omitempty"`
	SupersedeNote  string `json:"supersede_note,omitempty"`
	ProvenanceNote string `json:"provenance_note,omitempty"`
}

type AssistantEntryScope struct {
	Executor string   `json:"executor"`
	Machine  []string `json:"machine"`
	Project  []string `json:"project"`
	Personal bool     `json:"personal"`
}

// AssistantEntryApplicabilityMode is the three-way value of one applicability
// dimension of a memory extension entry (schema/extension/memory.schema.json
// "MemoryApplicabilityMode"): limited names the places, actors or window the
// entry is for; any states the dimension is unrestricted; unstated means the
// entry never says how far it reaches, so the hub neither narrows it to its
// origin nor widens it to global.
type AssistantEntryApplicabilityMode string

const (
	AssistantEntryApplicabilityLimited  AssistantEntryApplicabilityMode = "limited"
	AssistantEntryApplicabilityAny      AssistantEntryApplicabilityMode = "any"
	AssistantEntryApplicabilityUnstated AssistantEntryApplicabilityMode = "unstated"
)

// Valid reports whether m is one of the three applicability modes. Unknown
// strings still decode and re-encode unchanged: Valid only classifies, and the
// memory source's per-entry validation drops an entry whose block uses one.
func (m AssistantEntryApplicabilityMode) Valid() bool {
	switch m {
	case AssistantEntryApplicabilityLimited, AssistantEntryApplicabilityAny, AssistantEntryApplicabilityUnstated:
		return true
	}
	return false
}

// AssistantEntryPlaceKind is one level of the wide-to-narrow applicability
// line: the product/system, a space, a project or workspace, or one task.
type AssistantEntryPlaceKind string

const (
	AssistantEntryPlaceSystem  AssistantEntryPlaceKind = "system"
	AssistantEntryPlaceSpace   AssistantEntryPlaceKind = "space"
	AssistantEntryPlaceProject AssistantEntryPlaceKind = "project"
	AssistantEntryPlaceTask    AssistantEntryPlaceKind = "task"
)

// Valid reports whether k names a place level.
func (k AssistantEntryPlaceKind) Valid() bool {
	switch k {
	case AssistantEntryPlaceSystem, AssistantEntryPlaceSpace, AssistantEntryPlaceProject, AssistantEntryPlaceTask:
		return true
	}
	return false
}

// AssistantEntryPlaceID names one place on the applicability line (a system,
// space slug, project/workspace or task id). Opaque: never parsed.
type AssistantEntryPlaceID string

// AssistantEntryPlace is one place on the applicability line. ID is the stable
// slug or id the assembly compares against the conversation's facts; Name is the
// human-readable name rendered with the entry.
type AssistantEntryPlace struct {
	Kind AssistantEntryPlaceKind `json:"kind"`
	ID   AssistantEntryPlaceID   `json:"id"`
	Name string                  `json:"name,omitempty"`
}

// AssistantEntryWhere is the "where" applicability block: Mode is the three-way
// value, Places the set of places the entry was said in or used at, and
// Excluded the places the owner corrected as not applicable.
type AssistantEntryWhere struct {
	Mode       AssistantEntryApplicabilityMode `json:"mode"`
	Places     []AssistantEntryPlace           `json:"places,omitempty"`
	Excluded   []AssistantEntryPlace           `json:"excluded,omitempty"`
	Reincluded []AssistantEntryPlace           `json:"reincluded,omitempty"`
}

// AssistantEntryWho is the "who" applicability block: the actor roles the entry
// is for (main conversation, direction supervisor, dispatched worker,
// background processing).
type AssistantEntryWho struct {
	Mode      AssistantEntryApplicabilityMode `json:"mode"`
	Executors []string                        `json:"executors,omitempty"`
}

// AssistantEntryWhenEnd is the end of a validity window: a calendar date at
// day/month/year precision, or an event that closes the window (todo_closed).
type AssistantEntryWhenEnd struct {
	Date  string `json:"date,omitempty"`
	Event string `json:"event,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Label string `json:"label,omitempty"`
}

// AssistantEntryWhen is the "when" applicability block: the entry's own
// validity window with a start and an optional end.
type AssistantEntryWhen struct {
	Mode  AssistantEntryApplicabilityMode `json:"mode"`
	Start string                          `json:"start,omitempty"`
	End   *AssistantEntryWhenEnd          `json:"end,omitempty"`
}

// AssistantMemoryEntryID is an extension-local memory.entries id (without the
// hub's memory-extension: prefix). Opaque: never parsed by the hub.
type AssistantMemoryEntryID string

// AssistantMemoryConversationID is the receiving assistant conversation's
// stable id; empty for a worker/background delivery with no such conversation.
type AssistantMemoryConversationID string

// AssistantMemoryRole is the executor role recorded for a delivery round.
// The empty value means the current role could not be determined.
type AssistantMemoryRole string

const (
	AssistantMemoryRoleMain       AssistantMemoryRole = "main"
	AssistantMemoryRoleLeader     AssistantMemoryRole = "leader"
	AssistantMemoryRoleWorker     AssistantMemoryRole = "worker"
	AssistantMemoryRoleBackground AssistantMemoryRole = "background"
)

// Valid reports whether r is one of the four known roles (empty is the
// explicit unknown value, not a valid named role).
func (r AssistantMemoryRole) Valid() bool {
	switch r {
	case AssistantMemoryRoleMain, AssistantMemoryRoleLeader, AssistantMemoryRoleWorker, AssistantMemoryRoleBackground:
		return true
	}
	return false
}

// AssistantMemoryDeliveriesParams is assistant.memory_deliveries.list: the
// calling memory extension asks which of its own entry ids were actually
// delivered in the time range. Since is inclusive and Until exclusive; the
// zero Until means no upper bound.
type AssistantMemoryDeliveriesParams struct {
	EntryIDs []AssistantMemoryEntryID `json:"entry_ids"`
	Since    time.Time                `json:"since"`
	Until    time.Time                `json:"until,omitzero"`
	Limit    int                      `json:"limit,omitempty"`
}

// AssistantMemoryDelivery is one recorded delivery round of one calling
// extension. It carries entry ids and assembly metadata only, never entry
// text. ConversationID is empty for a dispatched worker or background path
// with no receiving assistant conversation; Space and Project are empty when
// the assembly could not establish them.
type AssistantMemoryDelivery struct {
	DeliveredAt    time.Time                     `json:"delivered_at"`
	EntryIDs       []AssistantMemoryEntryID      `json:"entry_ids"`
	ConversationID AssistantMemoryConversationID `json:"conversation_id"`
	Actor          AssistantMemoryRole           `json:"actor"`
	Space          string                        `json:"space"`
	Project        string                        `json:"project"`
	Scene          string                        `json:"scene"`
}

// AssistantMemoryDeliveriesResult is the read-only answer: matching rounds
// newest first and the journal's retention in days.
type AssistantMemoryDeliveriesResult struct {
	Deliveries    []AssistantMemoryDelivery `json:"deliveries"`
	RetentionDays int                       `json:"retention_days"`
}

// AssistantEntryDecision keeps unknown reversibility distinct from an explicit no.
type AssistantEntryDecision struct {
	Options    []string `json:"options"`
	Selected   []string `json:"selected"`
	Rejected   []string `json:"rejected"`
	Reason     string   `json:"reason"`
	Reversible *bool    `json:"reversible"`
}

type AssistantEntry struct {
	OriginSpace string               `json:"origin_space"`
	Category    []string             `json:"category"`
	ID          AssistantEntryID     `json:"id"`
	Type        AssistantEntryType   `json:"type"`
	Text        string               `json:"text"`
	Quote       string               `json:"quote"`
	Source      AssistantEntrySource `json:"source"`
	RelayedVia  []string             `json:"relayed_via"`
	Scope       AssistantEntryScope  `json:"scope"`
	At          time.Time            `json:"at"`
	// ExpiresAt is zero when the entry never expires. The wire keeps the
	// former pointer field's shape: expires_at is always present, null while
	// no deadline is set (MarshalJSON, the plain tag also matches the plugin
	// schema's required key), and an explicit JSON null clears a reused
	// receiver's deadline (UnmarshalJSON).
	ExpiresAt  time.Time               `json:"expires_at"`
	Supersedes string                  `json:"supersedes"`
	Trust      string                  `json:"trust"`
	Status     AssistantEntryStatus    `json:"status"`
	By         string                  `json:"by"`
	Tag        []string                `json:"tag"`
	Decision   *AssistantEntryDecision `json:"decision,omitempty"`
	Rule       *AssistantEntryRule     `json:"rule,omitempty"`
	// Fact is the structured part of a managed factbook entry (type "fact"); absent on every legacy entry.
	Fact *AssistantFactEntry `json:"fact,omitempty"`
	// ExtID is the publishing extension's own id for the entry (a managed rulebook entry's stable reference).
	ExtID AssistantEntryExtID `json:"ext_id,omitempty"`
	// Where, Who and When are the optional applicability triple of a memory
	// extension entry (schema/extension/memory.schema.json).
	// Absent on every legacy entry, so the zero wire and every entry that does
	// not carry the blocks encode byte-identically; the assembler does not
	// filter or rewrite on them while applicability assembly is off; memoryapp evaluates them when it is on.
	Where *AssistantEntryWhere `json:"where,omitempty"`
	Who   *AssistantEntryWho   `json:"who,omitempty"`
	When  *AssistantEntryWhen  `json:"when,omitempty"`
	// MemoryExtension is the extension id that supplied a memory-source entry.
	// It is assembly-only provenance for the delivery journal and is never part
	// of the ledger wire (the custom marshal and json tag both omit it).
	MemoryExtension string `json:"-"`
	// MemoryDomain is the structured domain carried by a memory-source entry
	// (such as "work", "life", "health", "general"). Assembly-only provenance,
	// never part of the ledger wire.
	MemoryDomain string `json:"-"`
}

// MarshalJSON keeps the ledger entry's original wire bytes: every field in
// declaration order, expires_at always present and null while no deadline is
// set, exactly as the former *time.Time field encoded; a plain value
// time.Time would emit the zero timestamp instead. The local mirror declares
// the wire order in one place; TestAssistantEntryZeroWire fails if the two
// drift apart.
func (e AssistantEntry) MarshalJSON() ([]byte, error) {
	type wire struct {
		OriginSpace string                  `json:"origin_space"`
		Category    []string                `json:"category"`
		ID          AssistantEntryID        `json:"id"`
		Type        AssistantEntryType      `json:"type"`
		Text        string                  `json:"text"`
		Quote       string                  `json:"quote"`
		Source      AssistantEntrySource    `json:"source"`
		RelayedVia  []string                `json:"relayed_via"`
		Scope       AssistantEntryScope     `json:"scope"`
		At          time.Time               `json:"at"`
		ExpiresAt   *time.Time              `json:"expires_at"`
		Supersedes  string                  `json:"supersedes"`
		Trust       string                  `json:"trust"`
		Status      AssistantEntryStatus    `json:"status"`
		By          string                  `json:"by"`
		Tag         []string                `json:"tag"`
		Decision    *AssistantEntryDecision `json:"decision,omitempty"`
		Rule        *AssistantEntryRule     `json:"rule,omitempty"`
		Fact        *AssistantFactEntry     `json:"fact,omitempty"`
		ExtID       AssistantEntryExtID     `json:"ext_id,omitempty"`
		Where       *AssistantEntryWhere    `json:"where,omitempty"`
		Who         *AssistantEntryWho      `json:"who,omitempty"`
		When        *AssistantEntryWhen     `json:"when,omitempty"`
	}
	var expires *time.Time
	if !e.ExpiresAt.IsZero() {
		at := e.ExpiresAt
		expires = &at
	}
	return json.Marshal(wire{
		OriginSpace: e.OriginSpace,
		Category:    e.Category,
		ID:          e.ID,
		Type:        e.Type,
		Text:        e.Text,
		Quote:       e.Quote,
		Source:      e.Source,
		RelayedVia:  e.RelayedVia,
		Scope:       e.Scope,
		At:          e.At,
		ExpiresAt:   expires,
		Supersedes:  e.Supersedes,
		Trust:       e.Trust,
		Status:      e.Status,
		By:          e.By,
		Tag:         e.Tag,
		Decision:    e.Decision,
		Rule:        e.Rule,
		Fact:        e.Fact,
		ExtID:       e.ExtID,
		Where:       e.Where,
		Who:         e.Who,
		When:        e.When,
	})
}

// UnmarshalJSON decodes an entry while keeping the former pointer field's
// reuse contract: an absent expires_at keeps the receiver's deadline, an
// explicit JSON null clears it (a plain time.Time would keep the stale value),
// keys match case-insensitively, and the last duplicate key wins.
func (e *AssistantEntry) UnmarshalJSON(data []byte) error {
	return e.unmarshalJSON(data, false)
}

// UnmarshalJSONStrict keeps UnmarshalJSON's reuse contract (an absent
// expires_at keeps the receiver's deadline, an explicit null clears it, keys
// match case-insensitively and the last duplicate wins) but refuses unknown
// fields. Write boundaries decode through it: an outer decoder's
// DisallowUnknownFields stops at this custom UnmarshalJSON boundary, so
// without the strict pass a misspelt field inside an entry would be silently
// dropped. The storage read path stays on the lenient UnmarshalJSON, so
// entries a newer hub wrote still load during a rolling upgrade.
func (e *AssistantEntry) UnmarshalJSONStrict(data []byte) error {
	return e.unmarshalJSON(data, true)
}

func (e *AssistantEntry) unmarshalJSON(data []byte, strict bool) error {
	type alias AssistantEntry
	a := alias(*e)
	if strict {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return err
		}
		// Refuse trailing garbage and multi-value documents: a second JSON
		// value must not be silently ignored. With only whitespace left the
		// decoder returns io.EOF, so legal trailing whitespace still passes.
		if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
			return errors.New("assistant entry: trailing data")
		}
	} else if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*e = AssistantEntry(a)
	// The token scan only matters while a deadline is set: an entry without one
	// stores "expires_at": null, which has nothing to clear. The helper only
	// inspects top-level keys, so a null nested in another field never clears
	// the deadline.
	if e.ExpiresAt != (time.Time{}) && bytes.Contains(data, []byte("null")) && assistantEntryExpiresAtNull(data) {
		e.ExpiresAt = time.Time{}
	}
	return nil
}

// assistantEntryExpiresAtNull reports whether the last expires_at occurrence
// in the top-level JSON object, matched case-insensitively like encoding/json,
// carries null. The input already decoded successfully, so scan failures only
// mean "not an object" and answer false.
func assistantEntryExpiresAtNull(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	found, null := false, false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		name, ok := key.(string)
		if !ok {
			return false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		if strings.EqualFold(name, "expires_at") {
			found = true
			null = string(bytes.TrimSpace(raw)) == "null"
		}
	}
	return found && null
}

// AssistantEntryScopeFilter matches all specified dimensions; empty machine/project constraints on
// an entry apply everywhere. Personal is a filter, never a permission grant.
type AssistantEntryScopeFilter struct {
	Executor string   `json:"executor,omitempty"`
	Machine  []string `json:"machine,omitempty"`
	Project  []string `json:"project,omitempty"`
	Personal *bool    `json:"personal,omitempty"`
}

type AssistantEntriesParams struct {
	After   string                     `json:"after,omitempty"`
	Limit   int                        `json:"limit,omitempty"`
	By      string                     `json:"by,omitempty"`
	Trust   string                     `json:"trust,omitempty"`
	Status  AssistantEntryStatus       `json:"status,omitempty"`
	Scope   *AssistantEntryScopeFilter `json:"scope,omitempty"`
	Tag     string                     `json:"tag,omitempty"`
	Project string                     `json:"project,omitempty"`
	Type    AssistantEntryType         `json:"type,omitempty"`
}

type AssistantEntriesResult struct {
	Entries []AssistantEntry `json:"entries"`
	After   string           `json:"after"`
	HasMore bool             `json:"has_more"`
}

// AssistantEntriesChanged is the public invalidation payload, without internal routing metadata.
type AssistantEntriesChanged struct {
	ID       AssistantEntryID     `json:"id"`
	RecordID AssistantEntryID     `json:"record_id"`
	Status   AssistantEntryStatus `json:"status"`
	// Rulebook is the managed rulebook the changed entry belongs to; empty for any other entry.
	Rulebook string `json:"rulebook,omitempty"`
	// Factbook is the managed factbook the changed fact entry belongs to; empty for any other entry.
	Factbook string `json:"factbook,omitempty"`
}
