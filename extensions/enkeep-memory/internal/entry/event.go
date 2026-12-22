package entry

import (
	"bytes"
	"encoding/json"
)

// EventVersionV2 is the schema version for v2 delta/raw-JSON events (no base64 Data field).
const EventVersionV2 = 2

// ClaimForget is one claims-forgetting patch item: forget one unit (R), one
// (unit, day) pair (R and Day), or one era (Era).
type ClaimForget struct {
	R   string `json:"r,omitempty"`
	Day string `json:"day,omitempty"`
	Era string `json:"era,omitempty"`
}

// EventPatch is the minimal semantic payload stored in Event.Patch for v2 events.
// Nil pointer/slice fields indicate "unchanged".
type EventPatch struct {
	// Entry carries a full Entry payload (non-base64 UTF-8 JSON) for create, initial observe, user edits,
	// and conservative lossless fallback when multiple complex fields change together.
	Entry *Entry `json:"entry,omitempty"`

	// Incremental evidence and observation updates (observe again / recording stamp / forgotten source).
	EvAdd        []Evidence `json:"ev_add,omitempty"`
	EvSet        []Evidence `json:"ev_set,omitempty"`
	EvClear      bool       `json:"ev_clear,omitempty"`
	ObsScenesAdd []string   `json:"obs_scenes_add,omitempty"`
	ObsWeeksAdd  []string   `json:"obs_weeks_add,omitempty"`
	Count        *int       `json:"count,omitempty"`
	ValidFrom    *string    `json:"valid_from,omitempty"`
	ValidTo      *string    `json:"valid_to,omitempty"`
	LedgerRef    *string    `json:"ledger_ref,omitempty"`
	Clock        *ClockKind `json:"clock,omitempty"`
	ScopesAdd    []Scope    `json:"scopes_add,omitempty"`
	ScopesSet    []Scope    `json:"scopes_set,omitempty"`
	ScopesClear  bool       `json:"scopes_clear,omitempty"`
	CatsSet      []Category `json:"cats_set,omitempty"`
	CatsClear    bool       `json:"cats_clear,omitempty"`
	Sensitive    *string    `json:"sensitive,omitempty"`
	OriginSpace  *string    `json:"origin_space,omitempty"`
	Leverage     *Leverage  `json:"leverage,omitempty"`
	Tagged       *bool      `json:"tagged,omitempty"`
	First        *string    `json:"first,omitempty"`
	Last         *string    `json:"last,omitempty"`

	// Status, flags, and impact review updates.
	Status   *Status  `json:"status,omitempty"`
	StatusAt *string  `json:"status_at,omitempty"`
	FlagsAdd []string `json:"flags_add,omitempty"`
	FlagsDel []string `json:"flags_del,omitempty"`
	Impact   *Impact  `json:"impact,omitempty"`

	// Filing, counters, merge/unmerge, abstract, card, and metadata updates.
	Parent        *string  `json:"parent,omitempty"`
	MembersAdd    []string `json:"members_add,omitempty"`
	MembersDel    []string `json:"members_del,omitempty"`
	MembersSet    []string `json:"members_set,omitempty"`
	MembersClear  bool     `json:"members_clear,omitempty"`
	CountersAdd   []string `json:"counters_add,omitempty"`
	CountersDel   []string `json:"counters_del,omitempty"`
	SituationsAdd []string `json:"situations_add,omitempty"`
	SituationsSet []string `json:"situations_set,omitempty"`
	MergedInto    *string  `json:"merged_into,omitempty"`
	PrevStatus    string   `json:"prev_status,omitempty"`
	Deleted       *bool    `json:"deleted,omitempty"`
	Pinned        *bool    `json:"pinned,omitempty"`
	Text          *string  `json:"text,omitempty"`
	Situation     *string  `json:"situation,omitempty"`
	Default       *string  `json:"default,omitempty"`
	Type          *string  `json:"type,omitempty"`
	ReportedOnly  *bool    `json:"reported_only,omitempty"`
	Domain        *string  `json:"domain,omitempty"`
	SingleSource  *bool    `json:"single_source,omitempty"`

	// Per-group claims updates (set insertion, unit/day/era forgetting, or full replacement for merge/freeze/migration).
	ClObs    []ClaimObs    `json:"cl_obs,omitempty"`
	ClForget []ClaimForget `json:"cl_forget,omitempty"`
	ClSet    *Claims       `json:"cl_set,omitempty"`

	// Recount instructs ReplayEntries to recompute derived counts/days/scopes after applying this patch.
	Recount bool `json:"recount,omitempty"`
	// KeepUpdated instructs ReplayEntries to leave Entry.Updated untouched instead of setting it to Event.At.
	KeepUpdated bool `json:"keep_updated,omitempty"`
	// Updated explicitly sets Entry.Updated when it differs from Event.At.
	Updated string `json:"updated,omitempty"`
}

// IsEmpty reports whether p carries no fields.
func (p *EventPatch) IsEmpty() bool {
	if p == nil {
		return true
	}
	return p.Entry == nil &&
		len(p.EvAdd) == 0 && len(p.EvSet) == 0 && !p.EvClear &&
		len(p.ObsScenesAdd) == 0 && len(p.ObsWeeksAdd) == 0 &&
		p.Count == nil && p.ValidFrom == nil && p.ValidTo == nil &&
		p.LedgerRef == nil && p.Clock == nil &&
		len(p.ScopesAdd) == 0 && len(p.ScopesSet) == 0 && !p.ScopesClear &&
		len(p.CatsSet) == 0 && !p.CatsClear &&
		p.Sensitive == nil && p.OriginSpace == nil && p.Leverage == nil &&
		p.Tagged == nil && p.First == nil && p.Last == nil &&
		p.Status == nil && p.StatusAt == nil &&
		len(p.FlagsAdd) == 0 && len(p.FlagsDel) == 0 && p.Impact == nil &&
		p.Parent == nil && len(p.MembersAdd) == 0 && len(p.MembersDel) == 0 &&
		len(p.MembersSet) == 0 && !p.MembersClear &&
		len(p.CountersAdd) == 0 && len(p.CountersDel) == 0 &&
		len(p.SituationsAdd) == 0 && len(p.SituationsSet) == 0 &&
		p.MergedInto == nil && p.PrevStatus == "" &&
		p.Deleted == nil && p.Pinned == nil &&
		p.Text == nil && p.Situation == nil && p.Default == nil && p.Type == nil &&
		p.ReportedOnly == nil && p.Domain == nil && p.SingleSource == nil &&
		len(p.ClObs) == 0 && len(p.ClForget) == 0 && p.ClSet == nil &&
		!p.Recount && !p.KeepUpdated && p.Updated == ""
}

// MarshalPatch encodes p as compact UTF-8 JSON without HTML escaping. Returns nil if p is empty.
func MarshalPatch(p *EventPatch) json.RawMessage {
	if p == nil || p.IsEmpty() {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return json.RawMessage(b)
}

// StrPtr returns a pointer to s.
func StrPtr(s string) *string { return &s }

// BoolPtr returns a pointer to b.
func BoolPtr(b bool) *bool { return &b }

// IntPtr returns a pointer to n.
func IntPtr(n int) *int { return &n }

// StatusPtr returns a pointer to st.
func StatusPtr(st Status) *Status { return &st }

// ClockPtr returns a pointer to ck.
func ClockPtr(ck ClockKind) *ClockKind { return &ck }
