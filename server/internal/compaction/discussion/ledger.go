// Package discussion manages bounded session evidence across transcript rewrites.
//
//persona:layer library
package discussion

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Ledger entries are excerpts, never permissions or inferred decisions.
type Ledger struct {
	session string
	profile assistantwire.CompactionProfile
	entries sections
}

type sections struct {
	Question    []string
	Constraints []string
	Rejected    []string
	Evidence    []string
	Corrections []string
	Open        []string
}

func clip(s string, limit int) string {
	if limit < len("…") {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	end := limit - len("…")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

// add keeps a bounded sequence of distinct, source-labelled excerpts.
func add(dst *[]string, line string, limit int) {
	if limit < len("…") || strings.TrimSpace(line) == "" {
		return
	}
	line = clip(line, limit)
	used := len(line)
	for _, v := range *dst {
		used += len(v) + 1
		if v == line {
			return
		}
	}
	*dst = append(*dst, line)
	for used > limit {
		used -= len((*dst)[0]) + 1
		*dst = (*dst)[1:]
	}
}

// Shrink the most expensive serialized section first. Preserve at least one
// excerpt per populated section even when markup expands into JSON escapes.
func (scan Ledger) Encode(limit int) []byte {
	if scan.profile == assistantwire.DiscussionProfile() && limit > maxBlock {
		limit = maxBlock
	}
	return scan.entries.encode(limit, limit == maxBlock)
}

func (l *sections) encode(limit int, keepSingleCorrection bool) []byte {
	if len(l.Question) == 0 {
		return nil
	}
	sections := []*[]string{&l.Question, &l.Constraints, &l.Rejected, &l.Evidence, &l.Corrections, &l.Open}
	for {
		data, _ := json.Marshal(l)
		if len(data)+len(prefix)+len(suffix) <= limit {
			return data
		}
		var largest *[]string
		cost := 0
		for _, s := range sections {
			// Keep the last complete position intact. Collection bounds
			// its escaped size independently of the other sections.
			if len(*s) == 0 || keepSingleCorrection && s == &l.Corrections && len(*s) == 1 {
				continue
			}
			// Skip single-entry sections that cannot be clipped further so
			// another shrinkable section can still bring the payload under limit.
			if len(*s) == 1 && len((*s)[0]) < 8 {
				continue
			}
			encoded, _ := json.Marshal(*s)
			if len(encoded) > cost {
				largest, cost = s, len(encoded)
			}
		}
		if largest == nil {
			return nil
		}
		entries := *largest
		if len(entries) > 1 {
			*largest = entries[1:]
			continue
		}
		*largest = []string{clip(entries[0], len(entries[0])/2)}
	}
}

const prefix = "<session-evidence>"
const suffix = "</session-evidence>"

// A profile travels inside the existing checkpoint field. Older readers
// ignore the extra key. New readers compare it with the live manager role.
type checkpoint struct {
	Profile string `json:"profile,omitempty"`
	sections
}

func ForRecovery(raw string, p assistantwire.CompactionProfile) string {
	if !p.Known() || raw == "" {
		return raw
	}
	var c checkpoint
	if len(raw) > p.Budget() || json.Unmarshal([]byte(raw), &c) != nil {
		return ""
	}
	name, _ := p.MarshalText()
	c.Profile = string(name)
	data, _ := json.Marshal(c)
	if len(data) <= p.Budget() {
		return string(data)
	}
	// Adding the profile field can push a near-budget legacy checkpoint past p.Budget();
	// shrink sections to fit both the serialized checkpoint and Render's wrapped block.
	profileHeader, _ := json.Marshal(struct {
		Profile string `json:"profile,omitempty"`
	}{Profile: c.Profile})
	limit := min(p.Budget(), p.Budget()-(len(profileHeader)-1)+len(prefix)+len(suffix))
	if len(c.sections.encode(limit, false)) == 0 {
		return ""
	}
	data, _ = json.Marshal(c)
	if len(data) > p.Budget() {
		return ""
	}
	return string(data)
}

func Render(raw string, p assistantwire.CompactionProfile) string {
	var l checkpoint
	if raw == "" || len(raw) > p.Budget() || !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &l) != nil || len(l.Question) == 0 || strings.TrimSpace(l.Question[0]) == "" {
		return ""
	}
	name, _ := p.MarshalText()
	if l.Profile != "" && l.Profile != string(name) {
		return ""
	}
	// Marshal again so embedded markup stays escaped even for a peer-supplied checkpoint.
	b, _ := json.Marshal(l.sections)
	block := prefix + string(b) + suffix
	if len(block) > p.Budget() {
		return ""
	}
	return block
}
