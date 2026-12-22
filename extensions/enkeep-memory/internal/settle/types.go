package settle

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Record is one extracted slot assertion fed to the settler. It is the
// settlement-level projection of an extracted assertion plus its evidence
// rows; the orchestration layer adapts persisted entry.Entry values into it.
// The package never reads or writes files itself.
type Record struct {
	// ID is the stable record identifier used in Decision.Closed/Dropped.
	ID string `json:"id"`
	// Slot is the fully-qualified slot key, e.g. "self|career.level". It may
	// be empty when the caller has already scoped the batch to Input.Slot.
	Slot string `json:"slot,omitempty"`
	// Value is the normalized slot value (the assertion's object/target).
	Value string `json:"value"`
	// Kind is one of the six envelope kinds; empty is a legacy/state-like row.
	Kind entry.EntryKind `json:"kind,omitempty"`
	// Vt is the all-kind valid-time block (shared with entry.Entry).
	Vt *entry.ValidTime `json:"vt,omitempty"`
	// Qual is the caliber qualifier rendered with the slot value.
	Qual string `json:"qual,omitempty"`
	// Ctx is the extraction context tag: ""/real means an ordinary utterance;
	// hypothetical|quote|test|joke|fiction are non-real and dropped at entry.
	Ctx string `json:"ctx,omitempty"`
	// Meta is the unit-level context ChannelOf needs (kind + transcription mark).
	Meta entry.UnitMeta `json:"meta,omitempty"`
	// Evs are the evidence lines anchoring the assertion. Channels are derived
	// per row through entry.ChannelOf; caller-supplied trust labels never raise
	// the channel.
	Evs []entry.Evidence `json:"evidence"`
}

// Input is the single settlement request.
type Input struct {
	// Slot is the fully-qualified slot being settled, e.g. "self|career.level".
	Slot string `json:"slot"`
	// Spec is the core slot table row. The zero value means an off-table
	// generic multi-value slot (no self-card projection, no fuse protection).
	// When Spec.Slot is empty the static table is consulted by Slot name.
	Spec SlotSpec `json:"spec,omitempty"`
	// Records are all candidate assertions for this slot (the full replay set;
	// the settler filters, groups and adjudicates them).
	Records []Record `json:"records"`
	// Corrections is the append-only correction/tombstone/untombstone log.
	Corrections []CorrectionEvent `json:"corrections,omitempty"`
	// AsOf is the deterministic current moment (YYYY/YYYY-MM/YYYY-MM-DD).
	AsOf string `json:"as_of"`
	// EntityAliases maps surface alias → canonical entity name for deterministic
	// value normalization (the ≤1 KB alias table applied at settlement).
	EntityAliases map[string]string `json:"entity_aliases,omitempty"`
}

// DropReason is the strict enumeration of Decision.Dropped reasons.
type DropReason string

const (
	DropTombstone  DropReason = "tombstone"   // invariant double-key tombstone hit
	DropNonReal    DropReason = "non_real"    // invariant hypothetical/quote/test/joke/fiction
	DropUnbound    DropReason = "unbound"     // invariant unresolved/other speaker/non-direct session on a self slot
	DropLowChannel DropReason = "low_channel" // C4 derived-only claim that may not fill a slot
	DropUncertain  DropReason = "uncertain"   // single unc=true C3 row must not write a slot alone
)

// ClosedInterval records one interval succession the orchestrator must persist:
// the old record ID gets Vt.T = ValidTo (the successor's valid-from). Records
// are never deleted.
type ClosedInterval struct {
	ID      string `json:"id"`
	ValidTo string `json:"valid_to"`
}

// EvidenceCoord is the compact coordinate of a supporting evidence line.
type EvidenceCoord struct {
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref"`
	Day    string `json:"day"`
	N      int    `json:"n,omitempty"`
}

// CurrentValue is one adjudicated current slot value.
type CurrentValue struct {
	Slot     string           `json:"slot"`
	Value    string           `json:"value"`
	RecordID string           `json:"record_id,omitempty"`
	Kind     entry.EntryKind  `json:"kind,omitempty"`
	Vt       *entry.ValidTime `json:"vt,omitempty"`
	Qual     string           `json:"qual,omitempty"`
	Channel  entry.Channel    `json:"channel,omitempty"`
	// Confirmed is false for a C3-only candidate on an empty core slot: it is
	// kept as a candidate with SingleASR but must not reach the self card.
	Confirmed bool `json:"confirmed"`
	// SingleASR marks a single speech-transcription source ("语音·待核").
	SingleASR bool `json:"single_asr,omitempty"`
	// Era stamps the evidence epoch of the winning group. It is empty for the
	// live daily lane and entry.EraHistory for a stable empty-slot fill
	// produced by the history executor; the Vt block carries the
	// historical date mark. Volatile history values never reach Current.
	Era string `json:"era,omitempty"`
	// Sources are the distinct evidence coordinates behind the value.
	Sources []EvidenceCoord `json:"sources,omitempty"`
}

// HistoricalValue is one settled history-era interval under history-era
// isolation. It is retained as a dated, replayable record (the executor
// persists the underlying entries and raw answers) but it is never projected as
// the present value of a volatile core slot and never replaces an existing live
// current. For a stable slot whose present is empty, the channel-qualified
// history winner is promoted into Decision.Current with Era=history instead;
// everything else lands here. Confirmed mirrors CurrentValue.Confirmed so
// callers can tell a channel-qualified historical anchor from a C3 candidate.
type HistoricalValue struct {
	Slot      string           `json:"slot"`
	Value     string           `json:"value"`
	RecordID  string           `json:"record_id,omitempty"`
	Kind      entry.EntryKind  `json:"kind,omitempty"`
	Vt        *entry.ValidTime `json:"vt,omitempty"`
	Qual      string           `json:"qual,omitempty"`
	Channel   entry.Channel    `json:"channel,omitempty"`
	Confirmed bool             `json:"confirmed"`
	Era       string           `json:"era"`
	Sources   []EvidenceCoord  `json:"sources,omitempty"`
}

// DisputedValue is a challenger that the fuse/channel rules refused to close
// the current value with. It is surfaced for the shadow review list.
type DisputedValue struct {
	Slot      string        `json:"slot"`
	Value     string        `json:"value"`
	RecordIDs []string      `json:"record_ids"`
	Channel   entry.Channel `json:"channel"`
	// Reason is the machine-readable refusal: lower_channel | fuse_not_met |
	// candidate_superseded | c4_candidate.
	Reason  string          `json:"reason"`
	Sources []EvidenceCoord `json:"sources,omitempty"`
}

// DroppedRecord is a record rejected at the settlement entry.
type DroppedRecord struct {
	ID     string     `json:"id"`
	Reason DropReason `json:"reason"`
}

// Decision is the pure settlement result. All slices are non-nil and
// deterministically ordered so repeated settlement and replay are byte-identical.
type Decision struct {
	Current  []CurrentValue   `json:"current"`
	Closed   []ClosedInterval `json:"closed"`
	Disputed []DisputedValue  `json:"disputed"`
	Dropped  []DroppedRecord  `json:"dropped"`
	// Historical holds invariant history-era interval views that must not become the
	// present current (volatile slots, or stable slots already owned by live
	// evidence). Stable empty-slot history fills are promoted into Current with
	// Era=entry.EraHistory and are not duplicated here.
	Historical []HistoricalValue `json:"historical"`
}

// CanonicalSlotKey normalizes a slot key for fingerprinting and namespace
// comparison: surrounding whitespace trimmed, the " | " namespace separator
// normalized to "|", and the whole key lower-cased (slot keys are lowercase
// contract names; this only makes "Self | Career.Level" compare equal).
func CanonicalSlotKey(slot string) string {
	s := strings.TrimSpace(slot)
	parts := strings.Split(s, "|")
	for i, p := range parts {
		parts[i] = strings.ToLower(strings.TrimSpace(p))
	}
	return strings.Join(parts, "|")
}

// StripNamespace removes a leading "self|" (or any "ns|") prefix and returns
// the bare attribute name.
func StripNamespace(slot string) string {
	k := CanonicalSlotKey(slot)
	if i := strings.Index(k, "|"); i >= 0 {
		return k[i+1:]
	}
	return k
}

// recordInSlot reports whether a record belongs to the requested slot. A record
// with an empty Slot is treated as already scoped to the Input.Slot batch.
func recordInSlot(recordSlot, inputSlot string) bool {
	if strings.TrimSpace(recordSlot) == "" {
		return true
	}
	return CanonicalSlotKey(recordSlot) == CanonicalSlotKey(inputSlot)
}

// NormalizeValue applies deterministic value normalization: trim, collapse
// internal whitespace runs to single spaces, then apply the entity alias map
// (case-insensitive surface key → canonical value). It is the settlement-layer
// alias correction (整理期过滤 3); the original quote/text is never rewritten.
func NormalizeValue(raw string, aliases map[string]string) string {
	v := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if len(aliases) > 0 {
		if canon, ok := aliases[strings.ToLower(v)]; ok && strings.TrimSpace(canon) != "" {
			v = strings.Join(strings.Fields(strings.TrimSpace(canon)), " ")
		}
	}
	return v
}

// canonicalValueKey is the fingerprint-grade normalization: case-folded and
// whitespace-collapsed, without alias expansion (Fingerprint is a standalone
// pure function with no alias parameter).
func canonicalValueKey(value string) string {
	return strings.ToLower(NormalizeValue(value, nil))
}

// Fingerprint is the value tombstone key: a deterministic hash of the
// normalized slot key plus the normalized value. The domain separator makes
// cross-field collisions impossible. It is stable across re-wordings that keep
// the same canonical slot value (a replayed old answer with changed wording
// but same slot/value still hits the tombstone).
func Fingerprint(slot, value string) string {
	h := sha256.Sum256([]byte(CanonicalSlotKey(slot) + "\x1f" + canonicalValueKey(value)))
	return hex.EncodeToString(h[:])
}
