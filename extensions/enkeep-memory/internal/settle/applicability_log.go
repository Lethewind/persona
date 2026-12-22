package settle

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

// This file is the persisted form of the applicability corrections that the
// replay in applicability_corrections.go computes over: the JSONL line
// format of applicability-corrections.jsonl, its validation, a tolerant
// decoder, and the per-group selection that turns the log into the ordered
// []ApplicabilityCorrection ComputeApplicability takes. It is a separate family member of the
// fact correction log (corrections.go) with its own file: the fact log
// requires a slot on every line and its readers count unreadable lines, so
// the two never share a file. Durable I/O and locking live in internal/store.
//
// The log is append-only. Nothing here edits or removes a line: a change of
// mind is a later revoke_applicability event.

// ApplicabilityLogVersion is the only line format version this reader knows.
// Lines with a larger version are skipped and reported, never guessed at.
const ApplicabilityLogVersion = 1

// ApplicabilityLogIDPrefix prefixes every content-derived event id.
const ApplicabilityLogIDPrefix = "ac-"

// MaxApplicabilityReasonRunes bounds the optional reason line. The reason is
// a short why, never a copy of anyone's words.
const MaxApplicabilityReasonRunes = 120

// MaxApplicabilityLogLineBytes is the shared upper bound enforced by both the
// writer (EncodeApplicabilityLogEvent) and the reader (DecodeApplicabilityLog)
// so every line the writer admits can be read back without hitting a scanner
// limit.
const MaxApplicabilityLogLineBytes = 1 << 20

// DefaultCorrectionGroupID is the single canonical group-key mapping shared by
// applicability-correction writers and readers across exits, offline CLIs,
// retirement, slot settlement, overview promotion, and offline audits. It trims
// outer whitespace and keeps each entry's own ID intact (split siblings such as
// "<id>-ap2" keep their own group ID).
func DefaultCorrectionGroupID(id string) string {
	return strings.TrimSpace(id)
}

// ApplicabilityLogBy is the grade of who recorded an event.
type ApplicabilityLogBy string

const (
	// ApplicabilityByUser is the user's own statement: their words in the
	// main conversation, or a confirmation they gave on the phone. Only this
	// grade may widen a whole dimension, and it always overrides reading.
	ApplicabilityByUser ApplicabilityLogBy = "user"
	// ApplicabilityByReading is one reading of what a sentence itself says,
	// the same grade as the extraction model's reading. It may narrow and
	// name an addressee, never widen a whole dimension, and never revoke a
	// user event.
	ApplicabilityByReading ApplicabilityLogBy = "reading"
	// ApplicabilityByPeriodic is the output of a periodic (daily, weekly,
	// monthly) process. Periodic processes only produce suggestions; such a
	// line has no effect here: it is rejected on append and skipped (and
	// counted) on selection.
	ApplicabilityByPeriodic ApplicabilityLogBy = "periodic"
)

// Basis kinds. Each grade accepts only its own kinds, so a "user" line can
// only point at the main conversation, a phone confirmation, or a supervisor
// relaying the user's words; a coding-session speaker labelled "user" has no
// kind and is rejected.
const (
	BasisUserSaid           = "user_said"
	BasisPhoneConfirmed     = "phone_confirmed"
	BasisSupervisorRelayed  = "supervisor_relayed"
	BasisDraftRuling        = "draft_ruling"
	BasisPeriodicSuggestion = "periodic_suggestion"
)

// OriginImport marks a correction log event written through applicability-import
// (recorded on explicit whole-system exclusions so offline audits can count them).
const OriginImport = "import"

// ApplicabilityBasis points at where the evidence for an event lives. It never
// carries the words themselves.
type ApplicabilityBasis struct {
	Kind   string `json:"kind"`
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref"`
	Day    string `json:"day"`
	N      int    `json:"n,omitempty"`
}

// ApplicabilityLogEvent is one append-only line of
// applicability-corrections.jsonl. The struct field order is the line's field
// order, so encoding the same event twice yields identical bytes.
type ApplicabilityLogEvent struct {
	V    int                         `json:"v"`
	ID   string                      `json:"id"`
	At   string                      `json:"at"`
	Type ApplicabilityCorrectionType `json:"type"`
	// Group is the opaque same-text group key the correction applies to,
	// produced by the caller's group function. Every entry mapped to the
	// same key receives the same corrections; readers compare it as a whole
	// string and never parse it.
	Group     string              `json:"group"`
	Dimension CorrectionDimension `json:"dimension,omitempty"`
	Place     *Place              `json:"place,omitempty"`
	Actor     ActorRole           `json:"actor,omitempty"`
	All       bool                `json:"all,omitempty"`
	Revokes   string              `json:"revokes,omitempty"`
	By        ApplicabilityLogBy  `json:"by"`
	Basis     ApplicabilityBasis  `json:"basis"`
	Reason    string              `json:"reason,omitempty"`
	Origin    string              `json:"origin,omitempty"`
}

// ApplicabilityLogIssue reports one unreadable or invalid line with its
// 1-based line number. The decoder skips the line and reads on.
type ApplicabilityLogIssue struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
	// Stopped marks a read that could not go past this line (a line longer
	// than the reader's limit, or a read error): later lines were not seen.
	Stopped bool `json:"stopped,omitempty"`
}

// Error implements error.
func (e ApplicabilityLogIssue) Error() string {
	return fmt.Sprintf("applicability-corrections.jsonl line %d: %s", e.Line, e.Reason)
}

// ApplicabilityLogEventID derives the content id of an event from every
// field except id and at: the same fact recorded twice gets the same id,
// which is how re-runs deduplicate.
func ApplicabilityLogEventID(ev ApplicabilityLogEvent) string {
	ev.ID = ""
	ev.At = ""
	if ev.V == 0 {
		ev.V = ApplicabilityLogVersion
	}
	b, err := json.Marshal(ev)
	if err != nil {
		// Every field is a plain string/bool/int; Marshal cannot fail.
		return ""
	}
	sum := sha256.Sum256(b)
	return ApplicabilityLogIDPrefix + hex.EncodeToString(sum[:16])
}

// FinalizeApplicabilityLogEvent normalizes the event, fills the format
// version (when unset) and the content id. Callers build an event, finalize
// it, then append it.
func FinalizeApplicabilityLogEvent(ev ApplicabilityLogEvent) ApplicabilityLogEvent {
	ev = NormalizeApplicabilityLogEvent(ev)
	if ev.V == 0 {
		ev.V = ApplicabilityLogVersion
	}
	ev.ID = ApplicabilityLogEventID(ev)
	return ev
}

// NormalizeApplicabilityLogEvent returns the canonical spelling of an event:
// surrounding spaces trimmed from every string, the dimension, the actor and
// the place system in lower case. The same fact therefore always gets the
// same content id. The group stays an opaque string apart from trimming.
func NormalizeApplicabilityLogEvent(ev ApplicabilityLogEvent) ApplicabilityLogEvent {
	ev.ID = strings.TrimSpace(ev.ID)
	ev.At = strings.TrimSpace(ev.At)
	ev.Group = strings.TrimSpace(ev.Group)
	ev.Dimension = CorrectionDimension(strings.ToLower(strings.TrimSpace(string(ev.Dimension))))
	ev.Actor = ActorRole(strings.ToLower(strings.TrimSpace(string(ev.Actor))))
	ev.Revokes = strings.TrimSpace(ev.Revokes)
	ev.Reason = strings.TrimSpace(ev.Reason)
	ev.Origin = strings.ToLower(strings.TrimSpace(ev.Origin))
	ev.Basis = normalizeApplicabilityBasis(ev.Basis)
	if ev.Place != nil {
		p := Place{
			System:  strings.ToLower(strings.TrimSpace(ev.Place.System)),
			Space:   strings.TrimSpace(ev.Place.Space),
			Project: strings.TrimSpace(ev.Place.Project),
			Task:    strings.TrimSpace(ev.Place.Task),
		}
		ev.Place = &p
	}
	return ev
}

func normalizeApplicabilityBasis(b ApplicabilityBasis) ApplicabilityBasis {
	b.Kind = strings.TrimSpace(b.Kind)
	b.Source = strings.TrimSpace(b.Source)
	b.Ref = strings.TrimSpace(b.Ref)
	b.Day = strings.TrimSpace(b.Day)
	return b
}

// applicabilityLogEventNormalized reports whether an event is already in its
// canonical spelling.
func applicabilityLogEventNormalized(ev ApplicabilityLogEvent) bool {
	a, errA := json.Marshal(ev)
	b, errB := json.Marshal(NormalizeApplicabilityLogEvent(ev))
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// ApplicabilityBasisKindAllowed reports whether a basis kind may back a line
// of the given grade.
func ApplicabilityBasisKindAllowed(by ApplicabilityLogBy, kind string) bool {
	switch by {
	case ApplicabilityByUser:
		return kind == BasisUserSaid || kind == BasisPhoneConfirmed || kind == BasisSupervisorRelayed
	case ApplicabilityByReading:
		return kind == BasisDraftRuling
	case ApplicabilityByPeriodic:
		return kind == BasisPeriodicSuggestion
	}
	return false
}

// ValidApplicabilityLogBy reports whether by is one of the three grades.
func ValidApplicabilityLogBy(by ApplicabilityLogBy) bool {
	switch by {
	case ApplicabilityByUser, ApplicabilityByReading, ApplicabilityByPeriodic:
		return true
	}
	return false
}

// ValidateApplicabilityBasis checks a basis against its grade. It returns a
// reason, or "" when valid.
func ValidateApplicabilityBasis(by ApplicabilityLogBy, b ApplicabilityBasis) string {
	kind := strings.TrimSpace(b.Kind)
	if kind == "" {
		return "missing required field: basis.kind"
	}
	if !ApplicabilityBasisKindAllowed(by, kind) {
		return fmt.Sprintf("basis.kind %q is not allowed for by %q", kind, by)
	}
	if strings.TrimSpace(b.Ref) == "" {
		return "missing required field: basis.ref"
	}
	if by == ApplicabilityByUser {
		if reason := userBasisOrigin(b); reason != "" {
			return reason
		}
	}
	if !isISODay(strings.TrimSpace(b.Day)) {
		return "basis.day must be YYYY-MM-DD"
	}
	if b.N < 0 {
		return "basis.n must not be negative"
	}
	return ""
}

// Sources and reference prefixes a user-grade basis may never point at: a
// coding-session transcript (its "user" speaker is an agent or a relay, not
// the user) and a draft ruling table (a reading, not the user's words).
var (
	userBasisRefusedSources = map[string]bool{"s3": true, "s4": true}
	userBasisRefusedRefs    = []string{"agents/", "draft/"}
)

// userBasisOrigin refuses a user-grade basis whose source or reference is a
// coding session or a draft, whatever kind it claims. It returns a reason, or
// "" when the origin is acceptable.
func userBasisOrigin(b ApplicabilityBasis) string {
	if src := strings.ToLower(strings.TrimSpace(b.Source)); userBasisRefusedSources[src] {
		return fmt.Sprintf("basis.source %q cannot back a user line", strings.TrimSpace(b.Source))
	}
	ref := strings.ToLower(strings.TrimSpace(b.Ref))
	for _, prefix := range userBasisRefusedRefs {
		if strings.HasPrefix(ref, prefix) {
			return fmt.Sprintf("basis.ref under %q cannot back a user line", prefix)
		}
	}
	return ""
}

// isISODay reports whether s is a calendar day spelled YYYY-MM-DD. It is
// written out by hand because this package reads no clock.
func isISODay(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	num := func(part string) int {
		n := 0
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return -1
			}
			n = n*10 + int(ch-'0')
		}
		return n
	}
	year, month, day := num(s[:4]), num(s[5:7]), num(s[8:])
	if year < 1 || month < 1 || month > 12 || day < 1 {
		return false
	}
	days := [...]int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}[month-1]
	if month == 2 && year%4 == 0 && (year%100 != 0 || year%400 == 0) {
		days = 29
	}
	return day <= days
}

// ValidateApplicabilityLogEvent checks the line format of one event (what the
// tolerant reader enforces). It returns a reason, or "" when valid. Periodic
// lines are well-formed here; they are refused on append and skipped on
// selection.
func ValidateApplicabilityLogEvent(ev ApplicabilityLogEvent) string {
	switch {
	case ev.V == 0:
		return "missing required field: v"
	case ev.V < 0:
		return fmt.Sprintf("invalid version %d", ev.V)
	case ev.V > ApplicabilityLogVersion:
		return fmt.Sprintf("unsupported version %d", ev.V)
	}
	if strings.TrimSpace(ev.ID) == "" {
		return "missing required field: id"
	}
	if ev.ID != strings.TrimSpace(ev.ID) {
		return "id has surrounding spaces"
	}
	if !strings.HasPrefix(ev.ID, ApplicabilityLogIDPrefix) || len(ev.ID) == len(ApplicabilityLogIDPrefix) {
		return fmt.Sprintf("id must be %q followed by a key", ApplicabilityLogIDPrefix)
	}
	if strings.TrimSpace(ev.At) == "" {
		return "missing required field: at"
	}
	switch ev.Type {
	case ApplicabilityNotHere, ApplicabilityHereToo, ApplicabilityRevoke:
	default:
		return fmt.Sprintf("unknown type %q", ev.Type)
	}
	if !ValidApplicabilityLogBy(ev.By) {
		return fmt.Sprintf("unknown by %q", ev.By)
	}
	if strings.TrimSpace(ev.Group) == "" {
		return "missing required field: group"
	}
	if reason := ValidateApplicabilityBasis(ev.By, ev.Basis); reason != "" {
		return reason
	}
	if n := utf8.RuneCountInString(ev.Reason); n > MaxApplicabilityReasonRunes {
		return fmt.Sprintf("reason exceeds %d runes (got %d)", MaxApplicabilityReasonRunes, n)
	}
	if ev.Origin != "" && ev.Origin != OriginImport {
		return fmt.Sprintf("unknown origin %q", ev.Origin)
	}

	if ev.Type == ApplicabilityRevoke {
		if strings.TrimSpace(ev.Revokes) == "" {
			return "revoke_applicability requires revokes"
		}
		if ev.Dimension != "" || ev.Place != nil || ev.Actor != "" || ev.All {
			return "revoke_applicability carries no dimension, place, actor or all"
		}
		return ""
	}
	if ev.Revokes != "" {
		return "only revoke_applicability carries revokes"
	}
	switch ev.Dimension {
	case CorrectionDimensionPlace:
		if ev.Actor != "" {
			return "a place event carries no actor"
		}
		if ev.All && ev.Place != nil {
			return "a place event with all carries no place"
		}
		hasPlace := ev.Place != nil && !placeEmpty(*ev.Place)
		if hasPlace == ev.All {
			return "a place event names exactly one of place or all"
		}
		if hasPlace && strings.TrimSpace(ev.Place.System) == "" {
			return "place.system is required"
		}
		if hasPlace && ev.By == ApplicabilityByReading && ev.Type == ApplicabilityHereToo &&
			strings.TrimSpace(ev.Place.Space) == "" && strings.TrimSpace(ev.Place.Project) == "" && strings.TrimSpace(ev.Place.Task) == "" {
			// A bare system root widens every place of that system and drops
			// every source note there: the same reach as all, so a reading
			// cannot do it either.
			return "a reading cannot widen a whole system"
		}
	case CorrectionDimensionActor:
		if ev.Place != nil {
			return "an actor event carries no place"
		}
		hasActor := ev.Actor != ""
		if hasActor == ev.All {
			return "an actor event names exactly one of actor or all"
		}
		if hasActor && !isKnownActorRole(ev.Actor) {
			return fmt.Sprintf("unknown actor %q", ev.Actor)
		}
	case "":
		return "missing required field: dimension"
	default:
		return fmt.Sprintf("unknown dimension %q", ev.Dimension)
	}
	if ev.By == ApplicabilityByReading && ev.Type == ApplicabilityHereToo && ev.All {
		return "a reading cannot widen a whole dimension"
	}
	return ""
}

// ValidateApplicabilityLogAppend is the stricter check for a new line: the
// line format, a writable grade (periodic is refused), and an id that matches
// the content.
func ValidateApplicabilityLogAppend(ev ApplicabilityLogEvent) string {
	if reason := ValidateApplicabilityLogEvent(ev); reason != "" {
		return reason
	}
	if ev.By == ApplicabilityByPeriodic {
		return "periodic lines are suggestions and are not written to the correction log"
	}
	if !applicabilityLogEventNormalized(ev) {
		return "event is not in canonical form (finalize it before appending)"
	}
	if want := ApplicabilityLogEventID(ev); ev.ID != want {
		return fmt.Sprintf("id %q does not match the event content (want %q)", ev.ID, want)
	}
	return ""
}

// EncodeApplicabilityLogEvent writes one event as a single compact JSON line
// followed by '\n'. Encoding the same event twice yields identical bytes.
// Lines exceeding MaxApplicabilityLogLineBytes are rejected so every written
// line stays within DecodeApplicabilityLog's line limit.
func EncodeApplicabilityLogEvent(w io.Writer, ev ApplicabilityLogEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode applicability correction %q: %w", ev.ID, err)
	}
	b = append(b, '\n')
	if len(b) > MaxApplicabilityLogLineBytes {
		return fmt.Errorf("encode applicability correction %q: line exceeds %d bytes (got %d)", ev.ID, MaxApplicabilityLogLineBytes, len(b))
	}
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("write applicability correction %q: %w", ev.ID, err)
	}
	return nil
}

// DecodeApplicabilityLog parses an applicability-corrections.jsonl stream. It
// returns the valid events in file order and one issue per malformed or
// invalid line (bad JSON, unknown version, unknown type or grade, missing
// fields). Blank lines are skipped. It never panics.
func DecodeApplicabilityLog(r io.Reader) ([]ApplicabilityLogEvent, []ApplicabilityLogIssue) {
	events := make([]ApplicabilityLogEvent, 0)
	issues := make([]ApplicabilityLogIssue, 0)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), MaxApplicabilityLogLineBytes)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var ev ApplicabilityLogEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			issues = append(issues, ApplicabilityLogIssue{Line: lineNo, Reason: "invalid JSON: " + err.Error()})
			continue
		}
		if reason := ValidateApplicabilityLogEvent(ev); reason != "" {
			issues = append(issues, ApplicabilityLogIssue{Line: lineNo, Reason: reason})
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		issues = append(issues, ApplicabilityLogIssue{Line: lineNo + 1, Reason: "scanner error: " + err.Error(), Stopped: true})
	}
	return events, issues
}

// ApplicabilityGroupOf maps an entry id to its same-text group with the
// caller's group function. The grouping rule is owned by the caller, not by
// this package; a nil function means an entry is its own group.
func ApplicabilityGroupOf(entryID string, groupOf func(string) string) string {
	id := strings.TrimSpace(entryID)
	if groupOf == nil {
		return id
	}
	return strings.TrimSpace(groupOf(id))
}

// ApplicabilitySelectStats counts what the selection left out for one group.
type ApplicabilitySelectStats struct {
	Group string `json:"group"`
	// Selected is the number of events handed to the replay.
	Selected int `json:"selected"`
	// Periodic counts periodic-grade lines skipped.
	Periodic int `json:"periodic"`
	// ReadingRevokesUser counts reading revokes that pointed at a user event
	// and were skipped.
	ReadingRevokesUser int `json:"reading_revokes_user"`
}

// SelectApplicabilityCorrections returns the corrections of the group of
// entryID, ready to pass as the corrections argument of
// ApplicabilityFromEntry. Events are filtered to the group, periodic lines
// and reading revokes of user events are dropped (and counted), then ordered
// reading first and user last, each keeping its file order. Because the replay lets a
// later event override an earlier one, this order makes every user event win
// over every reading without changing the replay. User lines are passed with
// DirectUser=true.
func SelectApplicabilityCorrections(events []ApplicabilityLogEvent, entryID string, groupOf func(string) string) ([]ApplicabilityCorrection, ApplicabilitySelectStats) {
	group := ApplicabilityGroupOf(entryID, groupOf)
	stats := ApplicabilitySelectStats{Group: group}
	out := make([]ApplicabilityCorrection, 0)
	if group == "" {
		return out, stats
	}
	byID := make(map[string]ApplicabilityLogBy, len(events))
	for _, ev := range events {
		id := strings.TrimSpace(ev.ID)
		if _, seen := byID[id]; !seen {
			byID[id] = ev.By
		}
	}
	var reading, user []ApplicabilityCorrection
	for _, ev := range events {
		if strings.TrimSpace(ev.Group) != group {
			continue
		}
		switch ev.By {
		case ApplicabilityByPeriodic:
			stats.Periodic++
			continue
		case ApplicabilityByReading:
			if ev.Type == ApplicabilityRevoke && byID[strings.TrimSpace(ev.Revokes)] == ApplicabilityByUser {
				stats.ReadingRevokesUser++
				continue
			}
			reading = append(reading, toApplicabilityCorrection(ev))
		case ApplicabilityByUser:
			user = append(user, toApplicabilityCorrection(ev))
		}
	}
	out = append(out, reading...)
	out = append(out, user...)
	stats.Selected = len(out)
	return out, stats
}

// SelectClaimsCorrections returns the corrections of the group of entryID with
// their grade preserved (Reading=true for reading-grade lines, false for
// user-grade lines), ready for ReadClaims, ReadEntryClaims, ReadClaimsMembers,
// and FoldForWire. Periodic lines and reading revokes pointing at user lines
// are skipped and counted; the remaining events keep their log order so
// claims-side revocation resolution and timestamp merging see the exact log
// order before grade precedence is applied.
func SelectClaimsCorrections(events []ApplicabilityLogEvent, entryID string, groupOf func(string) string) ([]ClaimsCorrection, ApplicabilitySelectStats) {
	group := ApplicabilityGroupOf(entryID, groupOf)
	stats := ApplicabilitySelectStats{Group: group}
	out := make([]ClaimsCorrection, 0)
	if group == "" {
		return out, stats
	}
	byID := make(map[string]ApplicabilityLogBy, len(events))
	for _, ev := range events {
		id := strings.TrimSpace(ev.ID)
		if _, seen := byID[id]; !seen {
			byID[id] = ev.By
		}
	}
	for _, ev := range events {
		if strings.TrimSpace(ev.Group) != group {
			continue
		}
		switch ev.By {
		case ApplicabilityByPeriodic:
			stats.Periodic++
			continue
		case ApplicabilityByReading:
			if ev.Type == ApplicabilityRevoke && byID[strings.TrimSpace(ev.Revokes)] == ApplicabilityByUser {
				stats.ReadingRevokesUser++
				continue
			}
			out = append(out, ClaimsCorrection{Event: toApplicabilityCorrection(ev), Reading: true})
		case ApplicabilityByUser:
			out = append(out, ClaimsCorrection{Event: toApplicabilityCorrection(ev), Reading: false})
		}
	}
	stats.Selected = len(out)
	return out, stats
}

// CorrectionAliasKind classifies how a predecessor group key relates to an
// active successor group key for read-time correction selection.
type CorrectionAliasKind string

const (
	// CorrectionAliasOneToOne is a 1-to-1 identity transition (such as an
	// overview pattern changing exit class or primary category while keeping
	// the same ov:<hex> pattern): both user-grade and reading-grade events
	// (exclusions, reinclusions, and revokes) follow to the successor.
	CorrectionAliasOneToOne CorrectionAliasKind = "one_to_one"
	// CorrectionAliasMerged is a many-to-one merge (or any multi-hop chain
	// containing at least one merge hop across ledger rules, overview
	// patterns, or curated entries): ONLY user-grade not_applicable_here and
	// revoke_applicability events follow (never applies_here_too, never
	// reading-grade).
	CorrectionAliasMerged CorrectionAliasKind = "merged"
)

// CorrectionAlias links one predecessor group key to an active target group
// key without modifying the append-only correction log.
type CorrectionAlias struct {
	From string
	Kind CorrectionAliasKind
}

type indexedClaimsCorrection struct {
	seq  int
	corr ClaimsCorrection
}

// ApplicabilityCorrectionIndex pre-indexes an applicability-corrections log by
// group key once per pass or request snapshot so per-entry correction lookup is
// O(1) instead of scanning the full log for every entry. Each indexed event
// also retains its original 0-based log sequence number so alias-merged slices
// preserve exact chronological append order. Periodic lines and reading revokes
// targeting user lines are filtered out once during indexing, preserving exact
// file order per group and returning the identical slice as
// SelectClaimsCorrections. The index is immutable after construction and safe
// for concurrent reads.
type ApplicabilityCorrectionIndex struct {
	byGroup    map[string][]ClaimsCorrection
	seqByGroup map[string][]indexedClaimsCorrection
}

// NewApplicabilityCorrectionIndex builds an immutable group-keyed index in a
// single O(len(events)) pass over events.
func NewApplicabilityCorrectionIndex(events []ApplicabilityLogEvent) *ApplicabilityCorrectionIndex {
	idx := &ApplicabilityCorrectionIndex{}
	if len(events) == 0 {
		return idx
	}
	byID := make(map[string]ApplicabilityLogBy, len(events))
	for _, ev := range events {
		id := strings.TrimSpace(ev.ID)
		if _, seen := byID[id]; !seen {
			byID[id] = ev.By
		}
	}
	byGroup := make(map[string][]ClaimsCorrection)
	seqByGroup := make(map[string][]indexedClaimsCorrection)
	for seq, ev := range events {
		group := strings.TrimSpace(ev.Group)
		if group == "" {
			continue
		}
		var cc ClaimsCorrection
		switch ev.By {
		case ApplicabilityByPeriodic:
			continue
		case ApplicabilityByReading:
			if ev.Type == ApplicabilityRevoke && byID[strings.TrimSpace(ev.Revokes)] == ApplicabilityByUser {
				continue
			}
			cc = ClaimsCorrection{Event: toApplicabilityCorrection(ev), Reading: true}
		case ApplicabilityByUser:
			cc = ClaimsCorrection{Event: toApplicabilityCorrection(ev), Reading: false}
		default:
			continue
		}
		byGroup[group] = append(byGroup[group], cc)
		seqByGroup[group] = append(seqByGroup[group], indexedClaimsCorrection{seq: seq, corr: cc})
	}
	if len(byGroup) > 0 {
		idx.byGroup = byGroup
		idx.seqByGroup = seqByGroup
	}
	return idx
}

// Select returns the pre-indexed two-grade corrections for entryID's group in
// O(1) time. Callers must treat the returned slice as read-only.
func (idx *ApplicabilityCorrectionIndex) Select(entryID string, groupOf func(string) string) []ClaimsCorrection {
	if idx == nil || len(idx.byGroup) == 0 {
		return nil
	}
	group := ApplicabilityGroupOf(entryID, groupOf)
	if group == "" {
		return nil
	}
	return idx.byGroup[group]
}

// SelectWithAliases returns the two-grade corrections for entryID's group
// merged with any inherited predecessor corrections defined in aliases,
// preserving original log line sequence order and deduplicating by event ID.
// When aliases is empty or entryID's group has no aliases, it returns the
// exact same pre-indexed slice as Select with zero allocations.
func (idx *ApplicabilityCorrectionIndex) SelectWithAliases(entryID string, groupOf func(string) string, aliases map[string][]CorrectionAlias) []ClaimsCorrection {
	if idx == nil || len(idx.byGroup) == 0 {
		return nil
	}
	group := ApplicabilityGroupOf(entryID, groupOf)
	if group == "" {
		return nil
	}
	if len(aliases) == 0 {
		return idx.byGroup[group]
	}
	preds := aliases[group]
	if len(preds) == 0 {
		return idx.byGroup[group]
	}
	merged := make([]indexedClaimsCorrection, 0, len(idx.seqByGroup[group])+len(preds))
	merged = append(merged, idx.seqByGroup[group]...)
	seenPred := map[string]bool{group: true}
	for _, al := range preds {
		from := strings.TrimSpace(al.From)
		if from == "" || seenPred[from] {
			continue
		}
		seenPred[from] = true
		for _, ic := range idx.seqByGroup[from] {
			if !aliasAllowsCorrection(al.Kind, ic.corr) {
				continue
			}
			merged = append(merged, ic)
		}
	}
	if len(merged) == 0 {
		return nil
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].seq < merged[j].seq
	})
	out := make([]ClaimsCorrection, 0, len(merged))
	seenID := make(map[string]bool, len(merged))
	for _, ic := range merged {
		if id := strings.TrimSpace(ic.corr.Event.ID); id != "" {
			if seenID[id] {
				continue
			}
			seenID[id] = true
		}
		out = append(out, ic.corr)
	}
	return out
}

func aliasAllowsCorrection(kind CorrectionAliasKind, cc ClaimsCorrection) bool {
	switch kind {
	case CorrectionAliasOneToOne:
		return true
	case CorrectionAliasMerged:
		if cc.Reading {
			return false
		}
		return cc.Event.Type == ApplicabilityNotHere || cc.Event.Type == ApplicabilityRevoke
	default:
		return false
	}
}

// SelectClaimsCorrectionsWithAliases is the single shared correction-selection
// entry point across online exits and offline audits. When idx is non-nil it
// queries idx.SelectWithAliases; otherwise it falls back to events.
func SelectClaimsCorrectionsWithAliases(
	events []ApplicabilityLogEvent,
	idx *ApplicabilityCorrectionIndex,
	entryID string,
	groupOf func(string) string,
	aliases map[string][]CorrectionAlias,
) []ClaimsCorrection {
	if idx != nil {
		return idx.SelectWithAliases(entryID, groupOf, aliases)
	}
	if len(events) == 0 {
		return nil
	}
	if len(aliases) == 0 {
		cs, _ := SelectClaimsCorrections(events, entryID, groupOf)
		return cs
	}
	return NewApplicabilityCorrectionIndex(events).SelectWithAliases(entryID, groupOf, aliases)
}

func toApplicabilityCorrection(ev ApplicabilityLogEvent) ApplicabilityCorrection {
	c := ApplicabilityCorrection{
		ID:         ev.ID,
		At:         ev.At,
		Type:       ev.Type,
		Dimension:  ev.Dimension,
		Revokes:    ev.Revokes,
		Actor:      ev.Actor,
		All:        ev.All,
		DirectUser: ev.By == ApplicabilityByUser,
	}
	if ev.Place != nil {
		p := *ev.Place
		c.Place = &p
	}
	return c
}
