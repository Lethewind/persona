package rulebook

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// History block anchors shared with read-only file materialization so legacy archives stay byte-intact.
const (
	ManagedHistoryStart = "<!-- managed-history-start -->"
	ManagedHistoryEnd   = "<!-- managed-history-end -->"
)

// EffectiveText returns compact_text when present, otherwise text.
func EffectiveText(e hubapi.LedgerEntry) string {
	if e.Rule != nil && strings.TrimSpace(e.Rule.CompactText) != "" {
		return strings.TrimSpace(e.Rule.CompactText)
	}
	return strings.TrimSpace(e.Text)
}

// EffectiveGroup returns the entry's rule group or DefaultGroup.
func EffectiveGroup(e hubapi.LedgerEntry) string {
	if e.Rule != nil && strings.TrimSpace(e.Rule.Group) != "" {
		return strings.TrimSpace(e.Rule.Group)
	}
	return DefaultGroup
}

// EffectivePriority returns the entry's rule priority (1..100) or DefaultPriority.
func EffectivePriority(e hubapi.LedgerEntry) int {
	if e.Rule != nil && e.Rule.Priority > 0 {
		return e.Rule.Priority
	}
	return DefaultPriority
}

// EffectiveKey returns the entry's rule key or its entry ID as a deterministic fallback.
func EffectiveKey(e hubapi.LedgerEntry) string {
	if e.Rule != nil && strings.TrimSpace(e.Rule.Key) != "" {
		return strings.TrimSpace(e.Rule.Key)
	}
	return strings.TrimSpace(e.ID)
}

// EffectiveStatus resolves an entry's runtime status at now (matching Hub SQL CTE semantics).
func EffectiveStatus(e hubapi.LedgerEntry, now time.Time) string {
	if e.Status == "wrong" {
		return "wrong"
	}
	if e.Superseded() {
		return "superseded"
	}
	if e.Expired(now) {
		return "expired"
	}
	return "active"
}

// IsActiveAt reports whether e is currently active at now.
func IsActiveAt(e hubapi.LedgerEntry, now time.Time) bool {
	return EffectiveStatus(e, now) == "active"
}

// CountLines counts rendered Markdown lines (matching wc -l on trailing-newline files).
func CountLines(s string) int {
	if s == "" {
		return 0
	}
	trimmed := strings.TrimSuffix(s, "\n")
	if trimmed == "" {
		return 0
	}
	return strings.Count(trimmed, "\n") + 1
}

// SHA256Hex returns the lowercase SHA-256 hex digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// RenderEntryLine renders one active rule entry as a deterministic Markdown bullet item.
func RenderEntryLine(e hubapi.LedgerEntry) string {
	body := normalizeRuleLines(EffectiveText(e))
	if body == "" {
		return ""
	}
	meta := formatEntryMeta(e)
	lines := strings.Split(body, "\n")
	first := strings.TrimPrefix(strings.TrimSpace(lines[0]), "- ")
	if len(lines) == 1 {
		if meta != "" {
			return "- " + first + " (" + meta + ")"
		}
		return "- " + first
	}
	var b strings.Builder
	b.WriteString("- ")
	b.WriteString(first)
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		b.WriteString("\n  ")
		b.WriteString(line)
	}
	if meta != "" {
		b.WriteString(" (")
		b.WriteString(meta)
		b.WriteByte(')')
	}
	return b.String()
}

func normalizeRuleLines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	rawLines := strings.Split(strings.TrimSpace(s), "\n")
	clean := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		l = strings.TrimSpace(l)
		if l != "" {
			clean = append(clean, l)
		}
	}
	return strings.Join(clean, "\n")
}

func formatEntryMeta(e hubapi.LedgerEntry) string {
	var parts []string
	if e.Rule != nil {
		if p := strings.TrimSpace(e.Rule.ProvenanceNote); p != "" {
			parts = append(parts, p)
		}
	}
	if e.ExpiresAt != nil && !e.ExpiresAt.IsZero() {
		parts = append(parts, "expires "+e.ExpiresAt.Format(time.DateOnly))
	}
	if e.Rule != nil {
		if u := strings.TrimSpace(e.Rule.UntilCondition); u != "" {
			parts = append(parts, "until: "+u)
		}
	}
	return strings.Join(parts, "; ")
}

// SortActiveEntries orders active entries deterministically within a group:
// priority descending, then key ascending, then id ascending.
func SortActiveEntries(entries []hubapi.LedgerEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		pi, pj := EffectivePriority(entries[i]), EffectivePriority(entries[j])
		if pi != pj {
			return pi > pj
		}
		ki, kj := EffectiveKey(entries[i]), EffectiveKey(entries[j])
		if ki != kj {
			return ki < kj
		}
		return entries[i].ID < entries[j].ID
	})
}

// OrderedGroups returns the deterministic group order: configured groups first in declared order,
// then any extra groups present in byGroup sorted alphabetically.
func OrderedGroups(cfgGroups []string, byGroup map[string][]hubapi.LedgerEntry) []string {
	var ordered []string
	seen := map[string]bool{}
	for _, g := range cfgGroups {
		g = strings.TrimSpace(g)
		if g == "" || seen[g] {
			continue
		}
		if len(byGroup[g]) > 0 {
			ordered = append(ordered, g)
			seen[g] = true
		}
	}
	var extras []string
	for g, list := range byGroup {
		if len(list) == 0 || seen[g] {
			continue
		}
		extras = append(extras, g)
	}
	sort.Slice(extras, func(i, j int) bool {
		li, lj := strings.ToLower(extras[i]), strings.ToLower(extras[j])
		if li != lj {
			return li < lj
		}
		return extras[i] < extras[j]
	})
	return append(ordered, extras...)
}

// RenderActive deterministically groups, sorts, and renders active rulebook entries to Markdown
// with checksum metadata, total line/byte counts, and per-section counts.
func RenderActive(cfg Config, entries []hubapi.LedgerEntry, opts RenderOptions) RenderResult {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	budget := EffectiveBudget(cfg, nil, nil)
	byGroup := map[string][]hubapi.LedgerEntry{}
	activeCount := 0
	for _, e := range entries {
		if !IsActiveAt(e, now) {
			continue
		}
		g := EffectiveGroup(e)
		byGroup[g] = append(byGroup[g], e)
		activeCount++
	}
	groups := OrderedGroups(cfg.Groups, byGroup)

	var body strings.Builder
	sectionLines := make(map[string]int, len(groups))
	sectionBytes := make(map[string]int, len(groups))

	for i, g := range groups {
		list := byGroup[g]
		SortActiveEntries(list)
		var sec strings.Builder
		sec.WriteString("## ")
		sec.WriteString(g)
		sec.WriteByte('\n')
		for _, e := range list {
			item := RenderEntryLine(e)
			if item == "" {
				continue
			}
			sec.WriteString(item)
			sec.WriteByte('\n')
		}
		secText := sec.String()
		sectionLines[g] = CountLines(secText)
		sectionBytes[g] = len(secText)
		if i > 0 {
			body.WriteByte('\n')
		}
		body.WriteString(secText)
	}

	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = strings.TrimSpace(cfg.Slug)
	}
	if title == "" {
		title = "Rulebook"
	}
	notice := strings.TrimSpace(cfg.HeaderNotice)
	if notice == "" {
		notice = "Generated read-only view from Persona ledger. Do not edit manually."
	}

	var headerBody strings.Builder
	headerBody.WriteString("# ")
	headerBody.WriteString(title)
	headerBody.WriteString("\n\n")
	for _, nl := range strings.Split(strings.ReplaceAll(notice, "\r\n", "\n"), "\n") {
		nl = strings.TrimSpace(nl)
		if nl == "" {
			continue
		}
		if strings.HasPrefix(nl, ">") {
			headerBody.WriteString(nl)
		} else {
			headerBody.WriteString("> ")
			headerBody.WriteString(nl)
		}
		headerBody.WriteByte('\n')
	}

	bodyText := body.String()
	contentWithoutMeta := headerBody.String()
	if bodyText != "" {
		contentWithoutMeta += "\n" + bodyText
	}
	// Pre-calculate line count including the 1-line metadata header comment.
	totalLines := 1 + CountLines(contentWithoutMeta)
	contentDigest := SHA256Hex(contentWithoutMeta)
	rev := opts.Revision
	if rev <= 0 {
		rev = activeCount
	}
	var metaComment strings.Builder
	fmt.Fprintf(&metaComment, "<!-- GENERATED READ-ONLY VIEW | rulebook: %s | rev: %d | sha256: %s | lines: %d/%d",
		cfg.Slug, rev, contentDigest[:8], totalLines, budget.MaxLines)
	if !opts.UpdatedAt.IsZero() {
		fmt.Fprintf(&metaComment, " | updated: %s", opts.UpdatedAt.Format(time.RFC3339))
	}
	metaComment.WriteString(" -->\n")

	full := metaComment.String() + contentWithoutMeta
	lines := CountLines(full)
	bytesN := len(full)
	fullSHA := SHA256Hex(full)

	res := RenderResult{
		Rulebook:       cfg.Slug,
		Title:          title,
		Revision:       rev,
		ActiveMarkdown: full,
		ActiveSHA256:   fullSHA,
		ActiveCount:    activeCount,
		Lines:          lines,
		MaxLines:       budget.MaxLines,
		Bytes:          bytesN,
		MaxBytes:       budget.MaxBytes,
		SectionLines:   sectionLines,
		SectionBytes:   sectionBytes,
		WithinBudget:   lines <= budget.MaxLines && bytesN <= budget.MaxBytes,
	}
	if opts.IncludeHistory {
		histMD, histCount := RenderHistory(cfg, entries, now)
		res.HistoryMarkdown = histMD
		res.HistoryCount = histCount
		res.HistorySHA256 = SHA256Hex(histMD)
	}
	res.Summary = fmt.Sprintf("rulebook=%s rev=%d active=%d history=%d lines=%d/%d bytes=%d/%d sha256=%s",
		cfg.Slug, res.Revision, res.ActiveCount, res.HistoryCount, res.Lines, res.MaxLines, res.Bytes, res.MaxBytes, res.ActiveSHA256[:12])
	return res
}

// RenderHistory deterministically renders superseded, expired, and wrong entries inside managed anchors.
func RenderHistory(cfg Config, all []hubapi.LedgerEntry, now time.Time) (string, int) {
	if now.IsZero() {
		now = time.Now()
	}
	succByOld := map[string]hubapi.LedgerEntry{}
	for _, e := range all {
		if e.Supersedes != "" {
			succByOld[e.Supersedes] = e
		}
	}
	type archivedRow struct {
		entry   hubapi.LedgerEntry
		status  string
		endedAt time.Time
		succID  string
		note    string
	}
	var rows []archivedRow
	for _, e := range all {
		st := EffectiveStatus(e, now)
		if st == "active" {
			continue
		}
		ended := e.At
		succID := ""
		note := ""
		if e.Rule != nil && strings.TrimSpace(e.Rule.SupersedeNote) != "" {
			note = strings.TrimSpace(e.Rule.SupersedeNote)
		}
		if succ, ok := succByOld[e.ID]; ok {
			succID = succ.ID
			if !succ.At.IsZero() {
				ended = succ.At
			}
			if succ.Rule != nil && strings.TrimSpace(succ.Rule.SupersedeNote) != "" {
				note = strings.TrimSpace(succ.Rule.SupersedeNote)
			}
		} else if st == "expired" && e.ExpiresAt != nil && !e.ExpiresAt.IsZero() {
			ended = *e.ExpiresAt
		}
		rows = append(rows, archivedRow{
			entry:   e,
			status:  st,
			endedAt: ended,
			succID:  succID,
			note:    note,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].endedAt.Equal(rows[j].endedAt) {
			return rows[i].endedAt.After(rows[j].endedAt)
		}
		return rows[i].entry.ID > rows[j].entry.ID
	})

	var b strings.Builder
	b.WriteString(ManagedHistoryStart)
	b.WriteByte('\n')
	fmt.Fprintf(&b, "## Archived Rules (%d)\n", len(rows))
	if len(rows) > 0 {
		b.WriteByte('\n')
	}
	for _, r := range rows {
		dateStr := "unknown"
		if !r.endedAt.IsZero() {
			dateStr = r.endedAt.Format(time.DateOnly)
		}
		text := strings.ReplaceAll(normalizeRuleLines(EffectiveText(r.entry)), "\n", " / ")
		fmt.Fprintf(&b, "- [%s] `%s` (%s, %s): %s", r.status, EffectiveKey(r.entry), EffectiveGroup(r.entry), dateStr, text)
		var tail []string
		if r.note != "" {
			tail = append(tail, "reason: "+r.note)
		}
		if r.succID != "" {
			tail = append(tail, "superseded_by: "+r.succID)
		}
		if len(tail) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(tail, "; "))
		}
		b.WriteByte('\n')
	}
	b.WriteString(ManagedHistoryEnd)
	b.WriteByte('\n')
	return b.String(), len(rows)
}

// BuildEntryViews converts ledger entries into rich EntryViews including supersede chain version depth and expiry flags.
func BuildEntryViews(entries []hubapi.LedgerEntry, now time.Time) []EntryView {
	if now.IsZero() {
		now = time.Now()
	}
	byID := make(map[string]hubapi.LedgerEntry, len(entries))
	succByID := make(map[string]string, len(entries))
	for _, e := range entries {
		byID[e.ID] = e
		if e.Supersedes != "" && e.Status != "wrong" {
			succByID[e.Supersedes] = e.ID
		}
	}
	today := now.Format(time.DateOnly)
	soonCutoff := now.AddDate(0, 0, 7)

	chainDepth := func(id string) int {
		depth := 1
		seen := map[string]bool{id: true}
		cur := byID[id]
		for cur.Supersedes != "" && !seen[cur.Supersedes] {
			seen[cur.Supersedes] = true
			depth++
			prev, ok := byID[cur.Supersedes]
			if !ok {
				break
			}
			cur = prev
		}
		return depth
	}

	views := make([]EntryView, 0, len(entries))
	for _, e := range entries {
		status := EffectiveStatus(e, now)
		rendered := RenderEntryLine(e)
		v := EntryView{
			ID:            e.ID,
			Rulebook:      e.RulebookSlug(),
			Key:           EffectiveKey(e),
			Group:         EffectiveGroup(e),
			Text:          strings.TrimSpace(e.Text),
			EffectiveText: EffectiveText(e),
			Priority:      EffectivePriority(e),
			Status:        status,
			By:            e.By,
			Trust:         e.Trust,
			At:            e.At,
			ExpiresAt:     e.ExpiresAt,
			Supersedes:    e.Supersedes,
			SupersededBy:  succByID[e.ID],
			Quote:         strings.TrimSpace(e.Quote),
			ExtID:         strings.TrimSpace(e.ExtID),
			Version:       chainDepth(e.ID),
			RenderedLines: CountLines(rendered),
			RenderedBytes: len(rendered),
		}
		if e.Rule != nil {
			v.CompactText = strings.TrimSpace(e.Rule.CompactText)
			v.ReviewBy = strings.TrimSpace(e.Rule.ReviewBy)
			v.UntilCondition = strings.TrimSpace(e.Rule.UntilCondition)
			v.SupersedeNote = strings.TrimSpace(e.Rule.SupersedeNote)
			v.ProvenanceNote = strings.TrimSpace(e.Rule.ProvenanceNote)
		}
		if status == "active" {
			if v.ReviewBy != "" && v.ReviewBy <= today {
				v.ReviewDue = true
			}
			if v.ExpiresAt != nil && !v.ExpiresAt.IsZero() && !v.ExpiresAt.After(soonCutoff) {
				v.ExpiringSoon = true
			}
		}
		views = append(views, v)
	}
	return views
}

// EvaluateBudget renders simulated active entries and checks both global and target-section hard line/byte limits.
// It never truncates content; when any limit is exceeded, it computes exact deficits and concrete retire/merge suggestions.
func EvaluateBudget(cfg Config, active []hubapi.LedgerEntry, targetGroup string, budget Budget, now time.Time) (RenderResult, BudgetReport) {
	if now.IsZero() {
		now = time.Now()
	}
	eff := EffectiveBudget(cfg, budget.SectionMaxLines, budget.SectionMaxBytes)
	if budget.MaxLines > 0 {
		eff.MaxLines = budget.MaxLines
	}
	if budget.MaxBytes > 0 {
		eff.MaxBytes = budget.MaxBytes
	}
	cfgForRender := cfg
	cfgForRender.MaxLines = eff.MaxLines
	cfgForRender.MaxBytes = eff.MaxBytes
	rendered := RenderActive(cfgForRender, active, RenderOptions{Now: now})

	rep := BudgetReport{
		ActiveEntries: rendered.ActiveCount,
		Lines:         rendered.Lines,
		MaxLines:      eff.MaxLines,
		Bytes:         rendered.Bytes,
		MaxBytes:      eff.MaxBytes,
		Section:       targetGroup,
	}
	if rendered.Lines > eff.MaxLines {
		rep.LineExcess = rendered.Lines - eff.MaxLines
	}
	if rendered.Bytes > eff.MaxBytes {
		rep.ByteExcess = rendered.Bytes - eff.MaxBytes
	}
	if targetGroup != "" {
		rep.SectionLines = rendered.SectionLines[targetGroup]
		rep.SectionBytes = rendered.SectionBytes[targetGroup]
		if lim := eff.SectionMaxLines[targetGroup]; lim > 0 {
			rep.SectionMaxLines = lim
			if rep.SectionLines > lim {
				rep.SectionLineExcess = rep.SectionLines - lim
			}
		}
		if lim := eff.SectionMaxBytes[targetGroup]; lim > 0 {
			rep.SectionMaxBytes = lim
			if rep.SectionBytes > lim {
				rep.SectionByteExcess = rep.SectionBytes - lim
			}
		}
	}
	rep.WithinBudget = rep.LineExcess == 0 && rep.ByteExcess == 0 && rep.SectionLineExcess == 0 && rep.SectionByteExcess == 0
	rendered.WithinBudget = rep.WithinBudget
	if !rep.WithinBudget {
		rep.Suggestions = buildBudgetSuggestions(active, targetGroup, rep.SectionLineExcess > 0 || rep.SectionByteExcess > 0, now)
	}
	return rendered, rep
}

func buildBudgetSuggestions(active []hubapi.LedgerEntry, targetGroup string, sectionOnly bool, now time.Time) []BudgetSuggestion {
	var pool []hubapi.LedgerEntry
	for _, e := range active {
		if !IsActiveAt(e, now) || e.ID == "" {
			continue
		}
		if sectionOnly && targetGroup != "" && EffectiveGroup(e) != targetGroup {
			continue
		}
		pool = append(pool, e)
	}
	if len(pool) == 0 {
		return nil
	}
	today := now.Format(time.DateOnly)
	soonCutoff := now.AddDate(0, 0, 14)

	type scored struct {
		s     BudgetSuggestion
		score int
		at    time.Time
	}
	var cands []scored
	seen := map[string]bool{}
	add := func(e hubapi.LedgerEntry, action, reason string, score int) {
		if seen[e.ID] {
			return
		}
		seen[e.ID] = true
		line := RenderEntryLine(e)
		cands = append(cands, scored{
			s: BudgetSuggestion{
				EntryID:  e.ID,
				Key:      EffectiveKey(e),
				Group:    EffectiveGroup(e),
				Priority: EffectivePriority(e),
				Lines:    CountLines(line),
				Bytes:    len(line),
				Action:   action,
				Reason:   reason,
			},
			score: score,
			at:    e.At,
		})
	}

	// 1. Expiring soon or review due.
	for _, e := range pool {
		if e.ExpiresAt != nil && !e.ExpiresAt.IsZero() && !e.ExpiresAt.After(soonCutoff) {
			add(e, "retire", "expiring_soon ("+e.ExpiresAt.Format(time.DateOnly)+")", 100)
		} else if e.Rule != nil && e.Rule.ReviewBy != "" && e.Rule.ReviewBy <= today {
			add(e, "retire", "review_due ("+e.Rule.ReviewBy+")", 90)
		}
	}

	// 2. Similar pairs in the same group that could be consolidated.
	bgs := make([]norm.BigramSet, len(pool))
	for i, e := range pool {
		bgs[i] = norm.NewBigramSet(EffectiveText(e))
	}
	for i := 0; i < len(pool); i++ {
		for j := i + 1; j < len(pool); j++ {
			if EffectiveGroup(pool[i]) != EffectiveGroup(pool[j]) {
				continue
			}
			sim := norm.JaccardSets(bgs[i], bgs[j])
			if sim >= 0.35 {
				add(pool[j], "merge", fmt.Sprintf("merge_candidate with %s (jaccard=%.2f)", EffectiveKey(pool[i]), sim), 80)
			}
		}
	}

	// 3. Low priority or oldest non-hard rules.
	sortedPool := slices.Clone(pool)
	sort.SliceStable(sortedPool, func(i, j int) bool {
		pi, pj := EffectivePriority(sortedPool[i]), EffectivePriority(sortedPool[j])
		if pi != pj {
			return pi < pj
		}
		if !sortedPool[i].At.Equal(sortedPool[j].At) {
			return sortedPool[i].At.Before(sortedPool[j].At)
		}
		return sortedPool[i].ID < sortedPool[j].ID
	})
	for _, e := range sortedPool {
		if EffectivePriority(e) >= HardPriorityThreshold {
			continue
		}
		if EffectivePriority(e) < DefaultPriority {
			add(e, "retire", fmt.Sprintf("low_priority (%d)", EffectivePriority(e)), 60)
		} else {
			add(e, "retire", "oldest_entry", 40)
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].s.Priority != cands[j].s.Priority {
			return cands[i].s.Priority < cands[j].s.Priority
		}
		if !cands[i].at.Equal(cands[j].at) {
			return cands[i].at.Before(cands[j].at)
		}
		return cands[i].s.EntryID < cands[j].s.EntryID
	})
	limit := min(len(cands), 5)
	out := make([]BudgetSuggestion, limit)
	for i := 0; i < limit; i++ {
		out[i] = cands[i].s
	}
	return out
}
