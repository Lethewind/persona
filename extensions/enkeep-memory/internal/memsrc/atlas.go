package memsrc

// Value-free memory atlas.
// The atlas is the lowest-ranked resident segment: a compact index of what the
// library holds — per-year timeline skeleton (year + original/record counts +
// event handles; sensitive categories as placeholders only), head entities and
// aliases, project names with status counts, at most 10 rule-cluster directory
// rows (cluster name + count, never rule body), and exactly two data-fetch
// usage lines.
//
// Strict value-free guarantee: no atlas line may contain any core-slot current value,
// including substring-level matches. The builder applies a deterministic
// sanitizer (case-insensitive for ASCII) that redacts every matched slot value
// and records the intercepted hits; entity directory rows that would carry a
// slot value are dropped outright. The atlas gate independently re-scans the
// final rendered lines with ScanSlotLeaks and requires zero hits. The map is
// an index only: it never renders slot values, qualifiers or rule text.

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	// AtlasMaxBytes is the locked map segment budget (wire measure).
	AtlasMaxBytes = 4096
	// AtlasMaxRuleClusters is the locked rule-cluster directory cap.
	AtlasMaxRuleClusters = 10
	// AtlasToolGuideLines is the fixed number of data-fetch usage lines.
	AtlasToolGuideLines = 2

	// Internal section caps keep the natural output inside AtlasMaxBytes; the
	// budget loop below is the hard guarantee.
	atlasMaxTimelineYears = 10
	atlasMaxHandlesPerRow = 3
	// AtlasMaxEntities / AtlasMaxProjects are exported so the orchestration
	// adapter can pre-limit its projections to the same caps.
	AtlasMaxEntities     = 12
	AtlasMaxProjects     = 12
	atlasMaxClusterInput = 10

	// AtlasRankBase is the top wire rank of the atlas band (below the self-card core
	// band ending at 974).
	AtlasRankBase = 973

	// atlasRedaction replaces an intercepted core-slot value in a map line.
	atlasRedaction = "[redacted]"
)

// AtlasTimelineRow is one per-year skeleton row input.
type AtlasTimelineRow struct {
	Year                string   `json:"year"`
	RawCount            int      `json:"raw_count"`    // original/source units for the year
	RecordCount         int      `json:"record_count"` // curated records touching the year
	Handles             []string `json:"handles,omitempty"`
	SensitiveCategories []string `json:"sensitive_categories,omitempty"` // category placeholders only
}

// AtlasEntityDir is one head entity/alias directory row input.
type AtlasEntityDir struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
	Kind    string   `json:"kind,omitempty"` // person | org | project | contact
}

// AtlasProjectRow is one project directory row with status counts.
type AtlasProjectRow struct {
	Name     string `json:"name"`
	Active   int    `json:"active"`
	Archived int    `json:"archived"`
}

// AtlasRuleCluster is one rule-cluster directory row (name + count only).
type AtlasRuleCluster struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// AtlasInput is the deterministic atlas source data. All fields are synthetic
// or projected counts/handles; the builder never receives slot values except
// through SlotValues (the slot-value leak guard set).
type AtlasInput struct {
	Lang         string
	Timeline     []AtlasTimelineRow
	Entities     []AtlasEntityDir
	Projects     []AtlasProjectRow
	RuleClusters []AtlasRuleCluster
	// SlotValues are the current core-slot values the map must not contain.
	SlotValues []string
}

// AtlasLine is one rendered map row.
type AtlasLine struct {
	Section string `json:"section"` // timeline | entity | project | cluster | tools
	Text    string `json:"text"`
}

// LeakHit is one substring match of a core slot value inside a map line.
type LeakHit struct {
	Line    int    `json:"line"`
	Section string `json:"section,omitempty"`
	Slot    string `json:"slot,omitempty"`
	Value   string `json:"value"`
	Match   string `json:"match"`
}

// AtlasMap is the built map.
type AtlasMap struct {
	Lines        []AtlasLine `json:"lines"`
	Bytes        int         `json:"bytes"`
	BlockedLeaks []LeakHit   `json:"blocked_leaks,omitempty"`
	Truncated    bool        `json:"truncated,omitempty"`
}

// slotMatcher reports whether line contains value as a substring. ASCII values
// are matched case-insensitively (defense against casing variants such as a
// project directory repeating an employer slot in another case); CJK and other
// scripts use the literal substring.
func slotMatcher(line, value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	if strings.Contains(line, v) {
		return true
	}
	if hasASCIILetter(v) {
		return strings.Contains(strings.ToLower(line), strings.ToLower(v))
	}
	return false
}

func hasASCIILetter(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

// sortedSlotValues dedupes the defense set and orders values longest-first so
// overlapping values (e.g. "Synth" and "SynthOrg") are redacted as the longer
// token first.
func sortedSlotValues(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// redactSlotValue replaces every occurrence of value in line with the
// redaction marker. For ASCII values the replacement is case-insensitive.
func redactSlotValue(line, value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return line
	}
	if hasASCIILetter(v) {
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(v))
		return re.ReplaceAllString(line, atlasRedaction)
	}
	return strings.ReplaceAll(line, v, atlasRedaction)
}

// sanitizeAtlasLine applies the full slot-value defense to one rendered line and
// returns the cleaned text plus the intercepted hits (one per matched value).
func sanitizeAtlasLine(section, text string, values []string) (string, []LeakHit) {
	var hits []LeakHit
	clean := text
	for _, v := range values {
		if slotMatcher(clean, v) || slotMatcher(text, v) {
			hits = append(hits, LeakHit{Section: section, Value: v, Match: v})
			clean = redactSlotValue(clean, v)
		}
	}
	return clean, hits
}

// ScanSlotLeaks independently scans rendered lines for substring matches of
// any slot value. It is the atlas gate's leak check (and is used by tests).
// Hits are ordered by line index then defense-set order.
func ScanSlotLeaks(lines []string, values []string) []LeakHit {
	vs := sortedSlotValues(values)
	var hits []LeakHit
	for i, line := range lines {
		for _, v := range vs {
			if slotMatcher(line, v) {
				hits = append(hits, LeakHit{Line: i, Value: v, Match: v})
			}
		}
	}
	return hits
}

// atlasToolGuideLines returns the fixed two data-fetch usage lines in the
// selected language. They name only real retrieval surfaces (the memory recall
// path and the enkeep rule tools) and contain no dynamic data.
func atlasToolGuideLines(zh bool) [AtlasToolGuideLines]string {
	if zh {
		return [AtlasToolGuideLines]string{
			"取数指引：本图只是索引；时间线句柄是 enkeep 条目 ID，按年份、项目或实体用记忆召回检索原件，不要把地图行当作事实。",
			"取数指引：规矩簇只列簇名与条数；用 enkeep_rule_list / enkeep_rulebook_render 或召回检索查看规矩正文与证据。",
		}
	}
	return [AtlasToolGuideLines]string{
		"Data guide: this map is an index only; timeline handles are enkeep entry IDs — fetch the originals with memory recall by year, project or entity, and never treat map rows as facts.",
		"Data guide: rule clusters list names and counts only; use enkeep_rule_list / enkeep_rulebook_render or recall search to read the actual rules and evidence.",
	}
}

func atlasKindLabel(kind string, zh bool) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if zh {
		switch k {
		case "person", "contact":
			return "人物"
		case "org", "organization":
			return "组织"
		case "project":
			return "项目"
		}
		return "实体"
	}
	switch k {
	case "person", "contact":
		return "person"
	case "org", "organization":
		return "org"
	case "project":
		return "project"
	}
	return "entity"
}

// BuildAtlasMap renders the value-free memory map from deterministic inputs,
// applies the slot-value filter and enforces the 4 KB budget by tail truncation.
// The returned map's Lines are guaranteed free of slot values by construction;
// BlockedLeaks records every intercepted attempt for observability/tests.
func BuildAtlasMap(in AtlasInput) *AtlasMap {
	zh := IsZhLang(in.Lang)
	values := sortedSlotValues(in.SlotValues)
	m := &AtlasMap{Lines: []AtlasLine{}, BlockedLeaks: []LeakHit{}}

	raw := make([]AtlasLine, 0, 64)
	blocked := []LeakHit{}

	// 1. Timeline skeleton: one row per year, years ascending.
	tl := append([]AtlasTimelineRow(nil), in.Timeline...)
	sort.SliceStable(tl, func(i, j int) bool { return tl[i].Year < tl[j].Year })
	if len(tl) > atlasMaxTimelineYears {
		tl = tl[len(tl)-atlasMaxTimelineYears:] // keep the most recent years
	}
	for _, row := range tl {
		year := strings.TrimSpace(row.Year)
		if year == "" {
			continue
		}
		handles := make([]string, 0, atlasMaxHandlesPerRow)
		for _, h := range row.Handles {
			h = strings.TrimSpace(h)
			if h == "" {
				continue
			}
			handles = append(handles, h)
			if len(handles) >= atlasMaxHandlesPerRow {
				break
			}
		}
		cats := make([]string, 0, len(row.SensitiveCategories))
		for _, c := range row.SensitiveCategories {
			c = strings.TrimSpace(c)
			if c != "" {
				cats = append(cats, c)
			}
		}
		var b strings.Builder
		b.WriteString(year)
		if zh {
			b.WriteString(" 年 · 原件 ")
			b.WriteString(strconv.Itoa(row.RawCount))
			b.WriteString(" · 记录 ")
			b.WriteString(strconv.Itoa(row.RecordCount))
		} else {
			b.WriteString(" · originals ")
			b.WriteString(strconv.Itoa(row.RawCount))
			b.WriteString(" · records ")
			b.WriteString(strconv.Itoa(row.RecordCount))
		}
		if len(handles) > 0 {
			if zh {
				b.WriteString(" · 句柄：")
			} else {
				b.WriteString(" · handles: ")
			}
			b.WriteString(strings.Join(handles, ", "))
		}
		if len(cats) > 0 {
			placeholders := make([]string, 0, len(cats))
			for _, c := range cats {
				placeholders = append(placeholders, "sensitive:"+c)
			}
			if zh {
				b.WriteString(" · 敏感类别占位：")
			} else {
				b.WriteString(" · sensitive categories: ")
			}
			b.WriteString(strings.Join(placeholders, ", "))
		}
		raw = append(raw, AtlasLine{Section: "timeline", Text: b.String()})
	}

	// 2. Head entities and aliases. Rows whose directory fields carry a core
	// slot value are dropped (the owner's own identity lives on the self card).
	ents := append([]AtlasEntityDir(nil), in.Entities...)
	sort.SliceStable(ents, func(i, j int) bool {
		if ents[i].Kind != ents[j].Kind {
			return ents[i].Kind < ents[j].Kind
		}
		return ents[i].Name < ents[j].Name
	})
	if len(ents) > AtlasMaxEntities {
		ents = ents[:AtlasMaxEntities]
	}
	for _, e := range ents {
		name := strings.TrimSpace(e.Name)
		if name == "" {
			continue
		}
		joined := name + " " + strings.Join(e.Aliases, " ")
		if hits := ScanSlotLeaks([]string{joined}, values); len(hits) > 0 {
			for _, h := range hits {
				h.Section = "entity"
				blocked = append(blocked, h)
			}
			continue
		}
		var b strings.Builder
		if zh {
			b.WriteString("实体（")
			b.WriteString(atlasKindLabel(e.Kind, true))
			b.WriteString("）：")
			b.WriteString(name)
		} else {
			b.WriteString("entity [")
			b.WriteString(atlasKindLabel(e.Kind, false))
			b.WriteString("]: ")
			b.WriteString(name)
		}
		aliases := make([]string, 0, len(e.Aliases))
		for _, a := range e.Aliases {
			if a = strings.TrimSpace(a); a != "" {
				aliases = append(aliases, a)
			}
		}
		if len(aliases) > 0 {
			if zh {
				b.WriteString("（别名：")
				b.WriteString(strings.Join(aliases, "、"))
				b.WriteString("）")
			} else {
				b.WriteString(" (aliases: ")
				b.WriteString(strings.Join(aliases, ", "))
				b.WriteString(")")
			}
		}
		raw = append(raw, AtlasLine{Section: "entity", Text: b.String()})
	}

	// 3. Project names with status counts.
	projs := append([]AtlasProjectRow(nil), in.Projects...)
	sort.SliceStable(projs, func(i, j int) bool { return projs[i].Name < projs[j].Name })
	if len(projs) > AtlasMaxProjects {
		projs = projs[:AtlasMaxProjects]
	}
	for _, p := range projs {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		var b strings.Builder
		if zh {
			b.WriteString("项目：")
			b.WriteString(name)
			b.WriteString(" · 进行中 ")
			b.WriteString(strconv.Itoa(p.Active))
			b.WriteString(" · 已归档 ")
			b.WriteString(strconv.Itoa(p.Archived))
		} else {
			b.WriteString("project: ")
			b.WriteString(name)
			b.WriteString(" · active ")
			b.WriteString(strconv.Itoa(p.Active))
			b.WriteString(" · archived ")
			b.WriteString(strconv.Itoa(p.Archived))
		}
		raw = append(raw, AtlasLine{Section: "project", Text: b.String()})
	}

	// 4. Rule-cluster directory: cluster name + count only, hard cap 10.
	clusters := append([]AtlasRuleCluster(nil), in.RuleClusters...)
	sort.SliceStable(clusters, func(i, j int) bool {
		if clusters[i].Count != clusters[j].Count {
			return clusters[i].Count > clusters[j].Count
		}
		return clusters[i].Name < clusters[j].Name
	})
	if len(clusters) > atlasMaxClusterInput {
		clusters = clusters[:atlasMaxClusterInput]
	}
	if len(clusters) > AtlasMaxRuleClusters {
		clusters = clusters[:AtlasMaxRuleClusters]
	}
	for _, c := range clusters {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			continue
		}
		if zh {
			raw = append(raw, AtlasLine{Section: "cluster", Text: "规矩簇：" + name + "（" + strconv.Itoa(c.Count) + " 条）"})
		} else {
			raw = append(raw, AtlasLine{Section: "cluster", Text: "rule cluster: " + name + " ×" + strconv.Itoa(c.Count)})
		}
	}

	// 5. Fixed two data-fetch guide lines (always last, always present).
	for _, ln := range atlasToolGuideLines(zh) {
		raw = append(raw, AtlasLine{Section: "tools", Text: ln})
	}

	// Sanitize every dynamic line and record intercepted leaks.
	cleaned := make([]AtlasLine, 0, len(raw))
	for _, ln := range raw {
		text, hits := sanitizeAtlasLine(ln.Section, ln.Text, values)
		for i := range hits {
			hits[i].Line = len(cleaned)
		}
		blocked = append(blocked, hits...)
		cleaned = append(cleaned, AtlasLine{Section: ln.Section, Text: text})
	}

	// Hard byte budget: drop tail lines (never the two tool guide lines while
	// any non-tool line remains) until the wire measure fits.
	wireBytes := func(lines []AtlasLine) int {
		n := 0
		for _, ln := range lines {
			n += len(ln.Text) + residentOverhead
		}
		return n
	}
	for wireBytes(cleaned) > AtlasMaxBytes && len(cleaned) > AtlasToolGuideLines {
		// Remove the last non-tool line from the tail.
		removed := false
		for i := len(cleaned) - 1; i >= 0; i-- {
			if cleaned[i].Section != "tools" {
				cleaned = append(cleaned[:i], cleaned[i+1:]...)
				m.Truncated = true
				removed = true
				break
			}
		}
		if !removed {
			break
		}
	}

	m.Lines = cleaned
	m.Bytes = wireBytes(cleaned)
	m.BlockedLeaks = blocked
	return m
}
