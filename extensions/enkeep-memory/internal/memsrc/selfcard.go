package memsrc

// Self card: deterministic projection of the settler's core-slot current values.
// The self card is the highest-ranked segment of the frozen first block: one
// line per core slot whose table row is marked ProjectToSelfCard, rendered
// strictly from settle.Decision.Current.
//
// Hard rules enforced here (all deterministic, no I/O, no clock):
//   - at most SelfCardMaxLines (12) lines and SelfCardMaxBytes (1200) wire bytes;
//     the locked core table has 13 projected rows, so when both caps bind the
//     lowest-priority table-order tail is dropped and reported in DroppedSlots;
//   - a slot whose adjudicated value is disputed never reaches the card: only
//     Decision.Current is read, and C3-only unconfirmed candidates
//     (CurrentValue.Confirmed=false) are excluded;
//   - every rendered line carries the slot's caliber qualifier (Qual) and a
//     minimal source label (channel + effective year/month); the exit gate
//     counts lines missing either;
//   - calendar-anchor slots (bio.birth_year) render the anchor value itself,
//     never a derived age: no per-year rewrite and no derive call.

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

const (
	// SelfCardMaxLines is the locked self-card line cap.
	SelfCardMaxLines = 12
	// SelfCardMaxBytes is the locked self-card segment budget in wire bytes
	// (line text plus the Hub's "- " / newline overhead is counted by the caller
	// via residentOverhead, matching Core15RuleBytes).
	SelfCardMaxBytes = 1200
	// SelfCardLineMaxBytes is the per-line UTF-8-safe hard clip so one oversized
	// value can never break the segment invariant.
	SelfCardLineMaxBytes = 240

	// SelfCardRankBase is the top wire rank of the self-card band. Up to 12
	// lines occupy 1000..989, strictly above the self-card surface core band (988..974) and
	// the atlas band (973 downward), so the Hub's rank-first budget spend order
	// is self card -> core nucleus -> map.
	SelfCardRankBase = 1000
)

// SelfCardLine is one projected core-slot row. The structured fields are the
// audit contract; Text is the rendered wire line.
type SelfCardLine struct {
	Slot        string `json:"slot"`
	Label       string `json:"label"`
	Value       string `json:"value"`
	Qual        string `json:"qual"`
	SourceLabel string `json:"source_label"`
	Text        string `json:"text"`
	Rank        int    `json:"rank"`
}

// SelfCard is the deterministic self-card projection. All slices are non-nil.
type SelfCard struct {
	Lines        []SelfCardLine `json:"lines"`
	Bytes        int            `json:"bytes"` // wire measure: sum(len(Text)+residentOverhead)
	LineCount    int            `json:"line_count"`
	DroppedSlots []string       `json:"dropped_slots,omitempty"`
}

// SelfCardSlotInput is one core slot's settled decision. The adapter runs
// settle.Settle per locked core row and passes the result here; the projection
// never re-adjudicates or merges entries itself.
type SelfCardSlotInput struct {
	Spec     settle.SlotSpec
	Decision settle.Decision
}

// selfCardLabel is the localized display label of a projected core slot. The
// table keys are the locked bare slot names from settle.CoreSlots.
var selfCardLabels = map[string]struct {
	en string
	zh string
}{
	"identity.name":           {"Name", "姓名"},
	"identity.aliases":        {"Aliases", "别名"},
	"bio.birth_year":          {"Birth year", "出生年"},
	"bio.hometown":            {"Hometown", "家乡"},
	"edu.highest":             {"Highest education", "最高学历"},
	"career.employer":         {"Employer", "雇主"},
	"career.level":            {"Career level", "职级"},
	"career.role":             {"Role", "岗位"},
	"career.team":             {"Team", "团队"},
	"loc.city":                {"City", "城市"},
	"lang.primary":            {"Primary language", "主要语言"},
	"work.primary_project":    {"Primary project", "主要项目"},
	"contact.primary_channel": {"Primary contact channel", "主要联系渠道"},
}

// IsZhLang reports whether lang selects Chinese fixed wording. Empty defaults
// to English for the deterministic self-card surface (the service passes the resolved
// UI language; tests exercise both).
func IsZhLang(lang string) bool {
	l := strings.ToLower(strings.TrimSpace(lang))
	return strings.HasPrefix(l, "zh")
}

func selfCardLabel(slot, lang string) string {
	lab, ok := selfCardLabels[strings.ToLower(strings.TrimSpace(slot))]
	if !ok {
		return slot
	}
	if IsZhLang(lang) {
		return lab.zh
	}
	return lab.en
}

// yearMonthTag extracts a minimal effective year/month tag from a YYYY,
// YYYY-MM or YYYY-MM-DD bound. It returns the year-month prefix when a month
// is present and the bare year otherwise; malformed/empty input returns "".
func yearMonthTag(bound string) string {
	b := strings.TrimSpace(bound)
	if len(b) >= 7 && b[4] == '-' && b[5] >= '0' && b[5] <= '9' && b[6] >= '0' && b[6] <= '9' {
		return b[:7]
	}
	if len(b) >= 4 {
		y := b[:4]
		for _, ch := range y {
			if ch < '0' || ch > '9' {
				return ""
			}
		}
		return y
	}
	return ""
}

// channelSourceLabel builds the minimal source tag "channel · YYYY-MM" from a
// settled current value's channel and its valid-time anchor / first evidence
// coordinate day. It returns the channel token alone when no date is available,
// and "" only when neither channel nor coordinate exists (the gate then flags
// the line's missing source label).
func channelSourceLabel(cv settle.CurrentValue) string {
	ch := strings.TrimSpace(string(cv.Channel))
	ym := ""
	if cv.Vt != nil {
		ym = yearMonthTag(cv.Vt.F)
	}
	if ym == "" {
		for _, s := range cv.Sources {
			if ym = yearMonthTag(s.Day); ym != "" {
				break
			}
		}
	}
	switch {
	case ch != "" && ym != "":
		return ch + " · " + ym
	case ch != "":
		return ch
	default:
		return ym
	}
}

// channelRank orders channels for choosing the representative source tag of a
// multi-value slot (strongest credential first).
func channelRank(ch string) int {
	switch strings.TrimSpace(ch) {
	case string(entry.ChannelConfirm):
		return 5
	case string(entry.ChannelCorrect):
		return 4
	case string(entry.ChannelTyped):
		return 3
	case string(entry.ChannelASR):
		return 2
	case string(entry.ChannelDerived):
		return 1
	default:
		return 0
	}
}

// bestSourceLabel picks the source label of the strongest-channel current.
func bestSourceLabel(cvs []settle.CurrentValue) string {
	best := ""
	bestRank := -1
	for _, cv := range cvs {
		lab := channelSourceLabel(cv)
		r := channelRank(string(cv.Channel))
		if r > bestRank || (r == bestRank && lab > best) {
			bestRank = r
			best = lab
		}
	}
	return best
}

// confirmedCurrents returns the adjudicated live currents that may reach the
// self card and core freeze signatures: Confirmed=true, non-empty value, and
// non-history era. A C3-only unconfirmed candidate or an era=history backfill
// fill on an empty stable core slot must not be projected into the standing
// self card or perturb same-day freeze signatures. (The atlas leak-defense set
// intentionally includes all Confirmed values regardless of Era.)
func confirmedCurrents(cur []settle.CurrentValue) []settle.CurrentValue {
	out := make([]settle.CurrentValue, 0, len(cur))
	for _, cv := range cur {
		if cv.Confirmed && strings.TrimSpace(cv.Value) != "" && strings.TrimSpace(cv.Era) != entry.EraHistory {
			out = append(out, cv)
		}
	}
	return out
}

// projectSlotValue projects one slot's current values into the line's Value,
// Qual and SourceLabel. Single slots take the single winner; multi slots join
// the coexisting values with a localized separator and carry the first
// non-empty qualifier and the strongest source tag.
func projectSlotValue(spec settle.SlotSpec, cvs []settle.CurrentValue, zh bool) (value, qual, source string) {
	sep := ", "
	if zh {
		sep = "、"
	}
	values := make([]string, 0, len(cvs))
	seen := map[string]bool{}
	for _, cv := range cvs {
		v := strings.Join(strings.Fields(strings.TrimSpace(cv.Value)), " ")
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		seen[strings.ToLower(v)] = true
		values = append(values, v)
		if qual == "" {
			qual = strings.TrimSpace(cv.Qual)
		}
	}
	value = strings.Join(values, sep)
	if spec.IsSingle() && len(cvs) > 0 {
		// Single-cardinality slots have exactly one adjudicated current; use
		// its own qualifier/source rather than the multi aggregation.
		cv := cvs[0]
		value = strings.TrimSpace(cv.Value)
		qual = strings.TrimSpace(cv.Qual)
		source = channelSourceLabel(cv)
		return value, qual, source
	}
	source = bestSourceLabel(cvs)
	return value, qual, source
}

// renderSelfCardLineBounded renders one wire line within maxBytes while
// preserving the complete label prefix and the full qual/source suffix. Only
// the middle slot value is UTF-8-safe truncated (with an ellipsis when too
// long), so a long value can never clip the caliber/source labels off the
// rendered Text.
func renderSelfCardLineBounded(label, value, qual, source string, zh bool, maxBytes int) string {
	prefix := label
	if zh {
		prefix += "："
	} else {
		prefix += ": "
	}
	var parts []string
	if q := strings.TrimSpace(qual); q != "" {
		parts = append(parts, q)
	}
	if s := strings.TrimSpace(source); s != "" {
		parts = append(parts, s)
	}
	tail := ""
	if len(parts) > 0 {
		if zh {
			tail = "（" + strings.Join(parts, " · ") + "）"
		} else {
			tail = " (" + strings.Join(parts, "; ") + ")"
		}
	}
	valueRoom := maxBytes - len(prefix) - len(tail)
	clipped := value
	switch {
	case valueRoom <= 0:
		clipped = ""
	case len(value) > valueRoom:
		clipped = clipUTF8BytesEllipsis(value, valueRoom)
	}
	return prefix + clipped + tail
}

// BuildSelfCard projects the locked projected core slots from settled
// decisions. Inputs may be given in any order; the locked CoreSlots table order
// is the priority and emission order. The result is deterministic for the same
// inputs (the settler already returns sorted slices).
func BuildSelfCard(inputs []SelfCardSlotInput, lang string) SelfCard {
	zh := IsZhLang(lang)
	bySlot := make(map[string]SelfCardSlotInput, len(inputs))
	for _, in := range inputs {
		bare := strings.ToLower(strings.TrimSpace(settle.StripNamespace(in.Spec.Slot)))
		if bare == "" {
			bare = strings.ToLower(strings.TrimSpace(in.Spec.Slot))
		}
		if bare != "" {
			bySlot[bare] = in
		}
	}

	card := SelfCard{Lines: []SelfCardLine{}, DroppedSlots: []string{}}
	bytes := 0
	for _, spec := range settle.CoreSlots {
		if !spec.ProjectToSelfCard {
			continue
		}
		in, ok := bySlot[strings.ToLower(spec.Slot)]
		if !ok {
			continue
		}
		cvs := confirmedCurrents(in.Decision.Current)
		if len(cvs) == 0 {
			continue
		}
		value, qual, source := projectSlotValue(spec, cvs, zh)
		if strings.TrimSpace(value) == "" {
			continue
		}
		// Legacy confirmed slots (e.g. an old city/team row) may carry no
		// explicit caliber. A deterministic semantic fallback keeps every
		// card line stably qualified; the exit gate still rejects a
		// hand-built line whose Qual/SourceLabel fields are empty.
		if strings.TrimSpace(qual) == "" {
			if zh {
				qual = "现行口径"
			} else {
				qual = "current"
			}
		}
		label := selfCardLabel(spec.Slot, lang)
		// Truncate only the middle value. The label prefix and the
		// full "(qual · source)" suffix are reserved in the byte budget, so
		// the rendered Text always retains the caliber and source labels.
		text := renderSelfCardLineBounded(label, value, qual, source, zh, SelfCardLineMaxBytes)
		wire := len(text) + residentOverhead
		if len(card.Lines) >= SelfCardMaxLines || bytes+wire > SelfCardMaxBytes {
			card.DroppedSlots = append(card.DroppedSlots, spec.Slot)
			continue
		}
		card.Lines = append(card.Lines, SelfCardLine{
			Slot:        spec.Slot,
			Label:       label,
			Value:       value,
			Qual:        qual,
			SourceLabel: source,
			Text:        text,
			Rank:        SelfCardRankBase - len(card.Lines),
		})
		bytes += wire
	}
	card.Bytes = bytes
	card.LineCount = len(card.Lines)
	return card
}

// CoreSlotSignature is a deterministic hash of every adjudicated confirmed
// core-slot current value (all 15 rows, including the non-projected sensitive
// family slots). The freeze gate breaks same-day reuse when this changes
// (a C0/C1 correction that changes a core value).
func CoreSlotSignature(inputs []SelfCardSlotInput) string {
	h := sha256.New()
	keys := make([]string, 0, len(inputs))
	byKey := map[string]SelfCardSlotInput{}
	for _, in := range inputs {
		bare := settle.StripNamespace(in.Spec.Slot)
		key := strings.ToLower(bare)
		keys = append(keys, key)
		byKey[key] = in
	}
	sort.Strings(keys)
	for _, key := range keys {
		in := byKey[key]
		h.Write([]byte(key))
		h.Write([]byte{0})
		for _, cv := range confirmedCurrents(in.Decision.Current) {
			h.Write([]byte(strings.TrimSpace(cv.Value)))
			h.Write([]byte{0x1f})
		}
		h.Write([]byte{0xff})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// CoreCorrectionSignature is the narrow freeze-break signature: it hashes only
// adjudicated live current core-slot values whose winning channel is C0 confirm
// or C1 correct. Ordinary C2 typed (and lower) intraday fluctuations and
// era=history fills do not move it, so they keep the same-day frozen snapshot;
// a C0 confirmation or a C1 correction that changes a core value moves it and
// breaks the freeze. It covers all 15 core rows, including the non-projected
// sensitive family slots. Every input slot key is hashed unconditionally so
// pure live upgrades preserve exact signature compatibility with prior versions.
func CoreCorrectionSignature(inputs []SelfCardSlotInput) string {
	h := sha256.New()
	keys := make([]string, 0, len(inputs))
	byKey := map[string]SelfCardSlotInput{}
	for _, in := range inputs {
		key := strings.ToLower(settle.StripNamespace(in.Spec.Slot))
		keys = append(keys, key)
		byKey[key] = in
	}
	sort.Strings(keys)
	for _, key := range keys {
		in := byKey[key]
		h.Write([]byte(key))
		h.Write([]byte{0})
		for _, cv := range confirmedCurrents(in.Decision.Current) {
			if cv.Channel != entry.ChannelConfirm && cv.Channel != entry.ChannelCorrect {
				continue
			}
			h.Write([]byte(strings.TrimSpace(cv.Value)))
			h.Write([]byte{0x1f})
		}
		h.Write([]byte{0xff})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
