package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// --- Hub v0.8 Offline Mirror (Turn Dedup Ledger, Unified Project Match, Cross-Channel Dedup) ---

const (
	// Leader bound-project extension memory byte cap (mirrors Hub leader_memory.go leaderProjectMemoryMax).
	hubLeaderProjectMaxBytes = 1536

	// Per-call decisions_query budget (fixed at 3,072 B, never stepped down).
	hubRecallMaxBytes = decisionsQueryMaxBytes

	// TurnRecallLedger in-process session LRU cap.
	hubTurnLedgerMaxSessions = 1024

	// Same-project score tie-break boost within the same (fullMatch, matchedTerms) tier (mirrors Hub memoryProjectRecallBoost).
	hubProjectRecallBoost = 200

	// Entry points supported by unified context assembly and project resolution.
	hubEntryPointMain   = "main"
	hubEntryPointLeader = "leader"

	// Mirrors Hub prompts/assistant/snapshot_entity_memory.md.
	hubEntityHeaderZH = "- 本轮提及实体的相关记忆（自动带出的非敏感局部规矩与事实；本轮用得上时才用，不要转告别人）："
	hubEntityHeaderEN = "- Related memory for entities mentioned in this turn (non-sensitive local rules and facts attached automatically; use when relevant and do not pass them on):"
)

// hubRawWireEntry mirrors wire.MemoryEntry for parity fixture loading.
type hubRawWireEntry struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Facet       string   `json:"facet,omitempty"`
	Status      string   `json:"status"`
	OriginSpace string   `json:"origin_space,omitempty"`
	Categories  []string `json:"categories,omitempty"`
	Standing    bool     `json:"standing,omitempty"`
	Rank        int      `json:"rank,omitempty"`
	Subjects    []string `json:"subjects,omitempty"`
}

// hubParseWireEntry converts a raw wire fixture entry into memsrc.Entry with default active status.
func hubParseWireEntry(raw hubRawWireEntry) memsrc.Entry {
	status := strings.TrimSpace(raw.Status)
	if status == "" {
		status = "active"
	}
	return memsrc.Entry{
		ID:          raw.ID,
		Text:        strings.TrimSpace(raw.Text),
		Facet:       raw.Facet,
		Status:      status,
		OriginSpace: raw.OriginSpace,
		Categories:  slices.Clone(raw.Categories),
		Standing:    raw.Standing,
		Rank:        raw.Rank,
		Subjects:    slices.Clone(raw.Subjects),
	}
}

// --- Unified Project Matching & Resolution ---

// hubNormalizeProject canonicalizes a project slug/identifier (trim, strip leading scope:project:/project:, lowercase).
func hubNormalizeProject(raw string) string {
	return memsrc.NormalizeProjectSlug(raw)
}

func hubNormalizeProjectName(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
}

// hubEntryProjectMatch implements the unified project matching function shared by leader project memory
// and decisions_query recall:
//   - hasProjectScope is true iff the entry carries at least one non-empty "scope:project:<X>" marker.
//   - When hasProjectScope is true: matchesProject is true iff at least one "scope:project:<X>" marker matches
//     projectSlug or projectName (preventing entries explicitly scoped to another project from bleeding in via bare mentions).
//   - When hasProjectScope is false: matchesProject is true iff a bare subject matches projectSlug or projectName exactly
//     (giving bare-name entries full equivalence with scope:project:<slug> entries while keeping global entries unexcluded).
func hubEntryProjectMatch(subjects []string, projectSlug, projectName string) (hasProjectScope, matchesProject bool) {
	normSlug := hubNormalizeProject(projectSlug)
	normName := hubNormalizeProjectName(projectName)
	if normName == normSlug {
		normName = ""
	}

	prefixMatched := false
	bareMatched := false
	for _, raw := range subjects {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if len(trimmed) >= len(memsrc.ProjectScopePrefix) && strings.EqualFold(trimmed[:len(memsrc.ProjectScopePrefix)], memsrc.ProjectScopePrefix) {
			scoped := hubNormalizeProject(trimmed[len(memsrc.ProjectScopePrefix):])
			if scoped == "" {
				continue
			}
			hasProjectScope = true
			if (normSlug != "" && scoped == normSlug) || (normName != "" && scoped == normName) {
				prefixMatched = true
			}
			continue
		}
		bare := strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
		if bare == "" {
			continue
		}
		if (normSlug != "" && bare == normSlug) || (normName != "" && bare == normName) {
			bareMatched = true
		}
	}
	if hasProjectScope {
		return true, prefixMatched
	}
	return false, bareMatched
}

// hubResolveRecallProject resolves the effective (projectSlug, projectName) for a decisions_query call:
//   - Non-empty explicitProject always takes precedence (normalized slug; if it matches boundSlug on a leader, carries boundName too).
//   - When explicitProject is empty: leader sessions fall back to their bound direction.Project (boundSlug, boundName);
//     main chat and agent_start sessions NEVER infer a project.
func hubResolveRecallProject(entryPoint, explicitProject, boundSlug, boundName string) (slug, name string) {
	if exp := hubNormalizeProject(explicitProject); exp != "" {
		if entryPoint == hubEntryPointLeader && hubNormalizeProject(boundSlug) == exp {
			return exp, strings.TrimSpace(boundName)
		}
		return exp, ""
	}
	if entryPoint == hubEntryPointLeader {
		bSlug := hubNormalizeProject(boundSlug)
		if bSlug != "" {
			return bSlug, strings.TrimSpace(boundName)
		}
		if bName := strings.TrimSpace(boundName); bName != "" {
			return hubNormalizeProject(bName), bName
		}
	}
	return "", ""
}

// hubResolveRecallProjectSNR mirrors Hub memrecall.ResolveProject using the same
// project normalizer as hubRecallEntryProjectMatch (rejecting only "" and "global").
func hubResolveRecallProjectSNR(entryPoint, explicitProject, boundSlug, boundName string) (slug, name string) {
	if exp := hubRecallNormalizeProject(explicitProject); exp != "" {
		if entryPoint == hubEntryPointLeader && hubRecallNormalizeProject(boundSlug) == exp {
			return exp, strings.TrimSpace(boundName)
		}
		return exp, ""
	}
	if entryPoint == hubEntryPointLeader {
		if bSlug := hubRecallNormalizeProject(boundSlug); bSlug != "" {
			return bSlug, strings.TrimSpace(boundName)
		}
		if bName := strings.TrimSpace(boundName); bName != "" {
			return hubRecallNormalizeProject(bName), bName
		}
	}
	return "", ""
}

// --- Unified Cross-Channel Dedup Chain ---

// hubTurnDedup tracks every entry already delivered in earlier Context() channels of the current turn
// across the unified chain: standing -> leader rulebook -> entity -> leader project -> recall.
type hubTurnDedup struct {
	IDs           map[string]bool
	NormTexts     map[string]bool
	RulebookRules []memsrc.RulebookRule
}

func newHubTurnDedup() *hubTurnDedup {
	return &hubTurnDedup{
		IDs:       map[string]bool{},
		NormTexts: map[string]bool{},
	}
}

// AddIDAndText records an ID and/or rendered text line as delivered in this turn.
func (d *hubTurnDedup) AddIDAndText(id, text string) {
	if d == nil {
		return
	}
	if id = strings.TrimSpace(id); id != "" {
		d.IDs[id] = true
	}
	if nt := normalizeHubMemoryLine(text); nt != "" {
		d.NormTexts[nt] = true
	}
}

// AddEntry records e as delivered in this turn.
func (d *hubTurnDedup) AddEntry(e memsrc.Entry) {
	d.AddIDAndText(e.ID, e.Text)
}

// AddStanding seeds d from standing entries in pool plus optional extra standing IDs/texts.
func (d *hubTurnDedup) AddStanding(pool []memsrc.Entry, visible func(memsrc.Entry) bool, extraIDs, extraTexts []string) []memsrc.Entry {
	var standing []memsrc.Entry
	for _, e := range pool {
		if !e.Standing {
			continue
		}
		if e.Status != "" && e.Status != "active" {
			continue
		}
		if visible != nil && !visible(e) {
			continue
		}
		if d.HasEntry(e) {
			continue
		}
		d.AddEntry(e)
		standing = append(standing, e)
	}
	for _, id := range extraIDs {
		d.AddIDAndText(id, "")
	}
	for _, raw := range extraTexts {
		s := strings.TrimSpace(raw)
		s = strings.TrimPrefix(s, "- ")
		d.AddIDAndText("", s)
	}
	return standing
}

// AddRulebookRules registers active managed rulebook rules delivered by the leader rulebook channel,
// enabling exact ID/text dedup AND memsrc.HubRulebookDuplicate semantic/lineage dedup.
func (d *hubTurnDedup) AddRulebookRules(rules []memsrc.RulebookRule) {
	if d == nil || len(rules) == 0 {
		return
	}
	for _, r := range rules {
		d.RulebookRules = append(d.RulebookRules, r)
		d.AddIDAndText(r.ID, r.Text)
		if r.ExtID != "" {
			d.AddIDAndText(r.ExtID, "")
		}
		if r.CompactText != "" {
			d.AddIDAndText("", r.CompactText)
		}
	}
}

// HasEntry reports whether e is already covered by any earlier channel in this turn
// (exact ID, normalized line text, or HubRulebookDuplicate match against leader rulebook rules).
func (d *hubTurnDedup) HasEntry(e memsrc.Entry) bool {
	if d == nil {
		return false
	}
	if e.ID != "" && d.IDs[e.ID] {
		return true
	}
	if nt := normalizeHubMemoryLine(e.Text); nt != "" && d.NormTexts[nt] {
		return true
	}
	if len(d.RulebookRules) > 0 {
		dup, _ := memsrc.HubRulebookDuplicate(memsrc.Candidate{
			ID:    e.ID,
			Text:  e.Text,
			Facet: e.Facet,
		}, d.RulebookRules)
		if dup {
			return true
		}
	}
	return false
}

// DeliveredIDs returns a sorted snapshot of all delivered IDs in d.
func (d *hubTurnDedup) DeliveredIDs() []string {
	if d == nil || len(d.IDs) == 0 {
		return nil
	}
	out := make([]string, 0, len(d.IDs))
	for id := range d.IDs {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// DeliveredTexts returns a sorted snapshot of all delivered normalized texts in d.
func (d *hubTurnDedup) DeliveredTexts() []string {
	if d == nil || len(d.NormTexts) == 0 {
		return nil
	}
	out := make([]string, 0, len(d.NormTexts))
	for nt := range d.NormTexts {
		out = append(out, nt)
	}
	slices.Sort(out)
	return out
}

func hubEntityHeader(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "en", "en-us", "en-gb", "english":
		return hubEntityHeaderEN
	default:
		return hubEntityHeaderZH
	}
}

func hubLeaderProjectHeader(projectName, lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "en", "en-us", "en-gb", "english":
		return fmt.Sprintf("- Direction project memory (%s):", projectName)
	default:
		return fmt.Sprintf("- 本方向绑定项目的扩展记忆（%s）：", projectName)
	}
}

// hubMainEntityMemorySectionWithDedup mirrors Hub mainEntityMemorySection plugged into the unified
// cross-channel dedup chain (skipping standing ∪ leader rulebook, and recording selected
// entries into dedup so leader project & recall skip them).
func hubMainEntityMemorySectionWithDedup(
	pool []memsrc.Entry,
	visible func(memsrc.Entry) bool,
	dedup *hubTurnDedup,
	query, lang string,
	maxBytes int,
) (string, []memsrc.Entry, int) {
	qTrim := strings.TrimSpace(hubClipUTF8Bytes(query, hubQueryMaxBytes))
	if qTrim == "" || len(pool) == 0 {
		return "", nil, 0
	}
	if maxBytes <= 0 {
		maxBytes = hubMainEntityMaxBytes
	}
	queryLower := strings.ToLower(qTrim)

	type matchedEntry struct {
		entry      memsrc.Entry
		hitCount   int
		longestHit int
		order      int
	}
	var matches []matchedEntry
	for idx, e := range pool {
		if e.Status != "" && e.Status != "active" {
			continue
		}
		if visible != nil && !visible(e) {
			continue
		}
		if len(e.Categories) > 0 || strings.TrimSpace(e.OriginSpace) != "" {
			continue
		}
		if dedup != nil && dedup.HasEntry(e) {
			continue
		}
		hits, longest := 0, 0
		seenSubjects := map[string]bool{}
		for _, subj := range hubRecallSubjects(e) {
			if n, ok := hubMatchEntityInQuery(queryLower, subj); ok {
				if !seenSubjects[subj] {
					seenSubjects[subj] = true
					hits++
				}
				if n > longest {
					longest = n
				}
			}
		}
		if hits == 0 {
			continue
		}
		matches = append(matches, matchedEntry{
			entry:      e,
			hitCount:   hits,
			longestHit: longest,
			order:      len(pool) - 1 - idx,
		})
	}
	if len(matches) == 0 {
		return "", nil, 0
	}
	slices.SortStableFunc(matches, func(x, y matchedEntry) int {
		if c := cmp.Compare(y.hitCount, x.hitCount); c != 0 {
			return c
		}
		if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.entry.Rank, x.entry.Rank); c != 0 {
			return c
		}
		return cmp.Compare(y.order, x.order)
	})

	left := maxBytes
	used := 0
	seenNorm := map[string]bool{}
	var lines []string
	var selected []memsrc.Entry
	for _, m := range matches {
		line := hubOneLine(hubContextBody(m.entry.Text))
		if line == "" {
			continue
		}
		normText := normalizeHubMemoryLine(line)
		if normText == "" || seenNorm[normText] {
			continue
		}
		if len(line) > left {
			continue
		}
		seenNorm[normText] = true
		left -= len(line)
		used += len(line)
		lines = append(lines, "  - "+line)
		selected = append(selected, m.entry)
		if dedup != nil {
			dedup.AddEntry(m.entry)
		}
		if left == 0 {
			break
		}
	}
	if len(lines) == 0 {
		return "", nil, 0
	}
	return hubEntityHeader(lang) + "\n" + strings.Join(lines, "\n") + "\n", selected, used
}

// hubLeaderProjectMemorySection mirrors Hub leaderProjectMemorySection upgraded to unified cross-channel dedup
// and unified entryProjectMatch (prefix "scope:project:<slug>" OR bare slug/name exact match).
func hubLeaderProjectMemorySection(
	pool []memsrc.Entry,
	visible func(memsrc.Entry) bool,
	dedup *hubTurnDedup,
	projectSlug, projectName, lang string,
	maxBytes int,
) (string, []memsrc.Entry, int) {
	normSlug := hubNormalizeProject(projectSlug)
	displayName := strings.TrimSpace(projectName)
	if displayName == "" {
		displayName = normSlug
	}
	if normSlug == "" && displayName == "" {
		return "", nil, 0
	}
	if maxBytes <= 0 {
		maxBytes = hubLeaderProjectMaxBytes
	}

	type matched struct {
		entry memsrc.Entry
		order int
	}
	var hits []matched
	for idx, e := range pool {
		if e.Status != "" && e.Status != "active" {
			continue
		}
		if visible != nil && !visible(e) {
			continue
		}
		if len(e.Categories) > 0 || strings.TrimSpace(e.OriginSpace) != "" {
			continue
		}
		if dedup != nil && dedup.HasEntry(e) {
			continue
		}
		// Unified project match (shared with decisions_query).
		_, matchedProj := hubEntryProjectMatch(hubRecallSubjects(e), normSlug, displayName)
		if !matchedProj {
			continue
		}
		hits = append(hits, matched{
			entry: e,
			order: len(pool) - 1 - idx,
		})
	}
	if len(hits) == 0 {
		return "", nil, 0
	}
	slices.SortStableFunc(hits, func(x, y matched) int {
		if c := cmp.Compare(y.entry.Rank, x.entry.Rank); c != 0 {
			return c
		}
		if c := cmp.Compare(y.order, x.order); c != 0 {
			return c
		}
		return strings.Compare(x.entry.ID, y.entry.ID)
	})

	left := maxBytes
	used := 0
	seenNorm := map[string]bool{}
	var lines []string
	var selected []memsrc.Entry
	for _, h := range hits {
		line := hubOneLine(hubContextBody(h.entry.Text))
		if line == "" || left <= 0 {
			continue
		}
		normText := normalizeHubMemoryLine(line)
		if normText == "" || seenNorm[normText] {
			continue
		}
		if len(line) > left {
			continue
		}
		seenNorm[normText] = true
		left -= len(line)
		used += len(line)
		lines = append(lines, "  - "+line)
		selected = append(selected, h.entry)
		if dedup != nil {
			dedup.AddEntry(h.entry)
		}
		if left == 0 {
			break
		}
	}
	if len(lines) == 0 {
		return "", nil, 0
	}
	return hubLeaderProjectHeader(displayName, lang) + "\n" + strings.Join(lines, "\n") + "\n", selected, used
}

// hubTurnContextRequest configures one Context() assembly turn.
type hubTurnContextRequest struct {
	Session              string
	EntryPoint           string // "main" (default) | "leader"
	Query                string // user turn text for main/leader
	Lang                 string // "zh-Hans" (default) | "en"
	Ack                  bool   // Ack does NOT increment turnGen or reset ledger
	RecoveryOnly         bool   // RecoveryOnly does NOT increment turnGen or reset ledger
	BoundProjectSlug     string // leader direction.Project slug
	BoundProjectName     string // leader KB project display name (optional)
	RulebookRules        []memsrc.RulebookRule
	ExtraStandingIDs     []string
	ExtraStandingTexts   []string
	IncludeEntitySection *bool // nil => true for main, false for leader; explicit true enables entity section in leader
	Pool                 []memsrc.Entry
	Visible              func(memsrc.Entry) bool
	EntityMaxBytes       int
	LeaderProjectMax     int
}

// hubTurnContextResult holds the exact channel-by-channel outputs of one Context() assembly.
type hubTurnContextResult struct {
	TurnGen            uint64
	StandingEntries    []memsrc.Entry
	RulebookIDs        []string
	EntitySection      string
	EntityEntries      []memsrc.Entry
	EntityBytes        int
	LeaderProjSection  string
	LeaderProjEntries  []memsrc.Entry
	LeaderProjBytes    int
	DeliveredIDs       []string
	DeliveredNormTexts []string
}

// hubAssembleTurnContext executes the unified cross-channel Context() assembly pipeline:
//
//	standing -> leader rulebook -> entity -> leader project
//
// and commits all delivered IDs/texts into ledger via BeginTurn (skipping BeginTurn on Ack/RecoveryOnly).
func hubAssembleTurnContext(req hubTurnContextRequest, ledger *hubTurnRecallLedger) hubTurnContextResult {
	entryPoint := strings.ToLower(strings.TrimSpace(req.EntryPoint))
	if entryPoint == "" {
		entryPoint = hubEntryPointMain
	}
	if req.Ack || req.RecoveryOnly {
		gen := uint64(0)
		if ledger != nil && req.Session != "" {
			gen = ledger.SessionGen(req.Session)
		}
		return hubTurnContextResult{TurnGen: gen}
	}

	vis := req.Visible
	if vis == nil {
		vis = hubVisible
	}
	dedup := newHubTurnDedup()
	res := hubTurnContextResult{}

	// 1. Standing channel (main & leader).
	res.StandingEntries = dedup.AddStanding(req.Pool, vis, req.ExtraStandingIDs, req.ExtraStandingTexts)

	// 2. Leader managed rulebooks channel (leader only).
	if entryPoint == hubEntryPointLeader && len(req.RulebookRules) > 0 {
		dedup.AddRulebookRules(req.RulebookRules)
		for _, r := range req.RulebookRules {
			if id := strings.TrimSpace(r.ID); id != "" {
				res.RulebookIDs = append(res.RulebookIDs, id)
			}
		}
	}

	// 3. Entity channel (main by default; optionally enabled on leader for full 5-channel chain parity).
	runEntity := entryPoint == hubEntryPointMain
	if req.IncludeEntitySection != nil {
		runEntity = *req.IncludeEntitySection
	}
	if runEntity {
		res.EntitySection, res.EntityEntries, res.EntityBytes =
			hubMainEntityMemorySectionWithDedup(req.Pool, vis, dedup, req.Query, req.Lang, req.EntityMaxBytes)
	}

	// 4. Leader bound-project memory channel (leader only, using unified hubEntryProjectMatch).
	if entryPoint == hubEntryPointLeader && (strings.TrimSpace(req.BoundProjectSlug) != "" || strings.TrimSpace(req.BoundProjectName) != "") {
		res.LeaderProjSection, res.LeaderProjEntries, res.LeaderProjBytes =
			hubLeaderProjectMemorySection(req.Pool, vis, dedup, req.BoundProjectSlug, req.BoundProjectName, req.Lang, req.LeaderProjectMax)
	}

	res.DeliveredIDs = dedup.DeliveredIDs()
	res.DeliveredNormTexts = dedup.DeliveredTexts()
	if ledger != nil && strings.TrimSpace(req.Session) != "" {
		res.TurnGen = ledger.BeginTurn(req.Session, req.Ack, req.RecoveryOnly, res.DeliveredIDs, res.DeliveredNormTexts)
	}
	return res
}

// --- Turn Deduplication Ledger ---

type hubTurnSessionSlot struct {
	session    string
	mu         sync.Mutex
	turnGen    uint64
	delivered  map[string]bool
	normTexts  map[string]bool
	tier1Bytes int
	lastSeq    uint64
}

// hubTurnRecallLedger mirrors Hub's TurnRecallLedger:
//   - Deduplication ONLY: never modifies the per-call 3,072 B budget (no budget staircase!).
//   - Per-session turnGen incremented only by normal Context() calls (never Ack or RecoveryOnly).
//   - Per-session mutex performs atomic reserve-and-commit across concurrent decisions_query calls (-race safe).
//   - No query fingerprint reset, no TTL expiry; in-process LRU capped at maxSessions (default 1,024).
//   - Empty after restart -> 100% degrades to 0.6.2 behavior.
type hubTurnRecallLedger struct {
	mu          sync.Mutex
	maxSessions int
	seq         uint64
	slots       map[string]*hubTurnSessionSlot
}

func newHubTurnRecallLedger(maxSessions int) *hubTurnRecallLedger {
	if maxSessions <= 0 {
		maxSessions = hubTurnLedgerMaxSessions
	}
	return &hubTurnRecallLedger{
		maxSessions: maxSessions,
		slots:       make(map[string]*hubTurnSessionSlot),
	}
}

func (l *hubTurnRecallLedger) getOrCreateSlot(session string) *hubTurnSessionSlot {
	session = strings.TrimSpace(session)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	if slot, ok := l.slots[session]; ok {
		slot.lastSeq = l.seq
		return slot
	}
	if len(l.slots) >= l.maxSessions {
		var oldestKey string
		var oldestSeq uint64
		for k, sl := range l.slots {
			if oldestKey == "" || sl.lastSeq < oldestSeq {
				oldestKey = k
				oldestSeq = sl.lastSeq
			}
		}
		if oldestKey != "" {
			delete(l.slots, oldestKey)
		}
	}
	slot := &hubTurnSessionSlot{
		session:   session,
		delivered: map[string]bool{},
		normTexts: map[string]bool{},
		lastSeq:   l.seq,
	}
	l.slots[session] = slot
	return slot
}

// SessionGen returns the current turn generation for session (0 if unknown).
func (l *hubTurnRecallLedger) SessionGen(session string) uint64 {
	session = strings.TrimSpace(session)
	if l == nil || session == "" {
		return 0
	}
	l.mu.Lock()
	slot := l.slots[session]
	l.mu.Unlock()
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	return slot.turnGen
}

// SessionCount returns the number of active sessions tracked in the LRU map.
func (l *hubTurnRecallLedger) SessionCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.slots)
}

// BeginTurn starts a new turn for session, incrementing turnGen and seeding the delivered set
// with Context()'s delivered IDs and normalized texts. Ack and RecoveryOnly are strict no-ops.
func (l *hubTurnRecallLedger) BeginTurn(session string, ack, recoveryOnly bool, contextIDs, contextNormTexts []string) uint64 {
	session = strings.TrimSpace(session)
	if l == nil || session == "" {
		return 0
	}
	if ack || recoveryOnly {
		return l.SessionGen(session)
	}
	slot := l.getOrCreateSlot(session)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	slot.turnGen++
	slot.delivered = make(map[string]bool, len(contextIDs))
	for _, id := range contextIDs {
		if id = strings.TrimSpace(id); id != "" {
			slot.delivered[id] = true
		}
	}
	slot.normTexts = make(map[string]bool, len(contextNormTexts))
	for _, nt := range contextNormTexts {
		if nt = strings.TrimSpace(nt); nt != "" {
			slot.normTexts[nt] = true
		}
	}
	slot.tier1Bytes = 0
	return slot.turnGen
}

// hubRecallRequest configures one decisions_query call against a Hub pool with turn deduplication and project matching.
type hubRecallRequest struct {
	Session          string
	EntryPoint       string // "main" (default) | "leader"
	Tag              string
	ExplicitProject  string
	BoundProjectSlug string
	BoundProjectName string
	Pool             []memsrc.Entry
	Visible          func(memsrc.Entry) bool
	MaxBytes         int // defaults to hubRecallMaxBytes (3,072 B); never stepped down
	SNREnabled       *bool
}

// hubRecallCallResult captures one decisions_query call's selected entries and diagnostics.
type hubRecallCallResult struct {
	EffectiveProjectSlug string
	EffectiveProjectName string
	Hits                 []memsrc.Entry
	Lines                []string
	Text                 string
	UsedBytes            int
	BudgetBytes          int
	SkippedByLedger      int
	ExcludedByProject    int
	CandidatesBeforePack int
	TruncatedByBudget    int
	Tier1Bytes           int
	SummaryHits          int
	SelectedTiers        []int
	SelectedLayers       []string
}

// RecallWithLedger executes one decisions_query call with atomic per-session deduplication
// and unified entryProjectMatch + leader fallback, preserving exact Hub sort keys (NO R_ctx!)
// and exact 3,072 B per-call budget (NO budget staircase!).
//
// Turn lifecycle boundary: RecallWithLedger uses getOrCreateSlot so legacy v0.8 parity
// fixtures that skip BeginTurn still deduplicate within a session. Callers simulating live
// turn lifecycles must call BeginTurn before RecallWithLedger (as hubReplayTurnArmV8WithSNR
// does via hubAssembleTurnContext). To test strict Hub post-restart no-active-turn fallback
// (no deduplication and tier1Used == 0 when BeginTurn has not run), call hubSelectRecallSNRInTurn.
func (l *hubTurnRecallLedger) RecallWithLedger(req hubRecallRequest) hubRecallCallResult {
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = hubRecallMaxBytes
	}
	entryPoint := strings.ToLower(strings.TrimSpace(req.EntryPoint))
	if entryPoint == "" {
		entryPoint = hubEntryPointMain
	}
	vis := req.Visible
	if vis == nil {
		vis = hubVisible
	}
	snrEnabled := hubRecallSNRFromEnvironment()
	if req.SNREnabled != nil {
		snrEnabled = *req.SNREnabled
	}
	var projSlug, projName string
	if snrEnabled {
		projSlug, projName = hubResolveRecallProjectSNR(entryPoint, req.ExplicitProject, req.BoundProjectSlug, req.BoundProjectName)
	} else {
		projSlug, projName = hubResolveRecallProject(entryPoint, req.ExplicitProject, req.BoundProjectSlug, req.BoundProjectName)
	}
	terms := hubRecallTerms(req.Tag)

	res := hubRecallCallResult{
		EffectiveProjectSlug: projSlug,
		EffectiveProjectName: projName,
		BudgetBytes:          maxBytes,
	}
	if len(req.Pool) == 0 {
		return res
	}

	if snrEnabled && (len(terms) > 0 || projSlug != "" || projName != "") {
		return l.recallWithLedgerSNR(req, maxBytes, vis, projSlug, projName, res)
	}

	var slot *hubTurnSessionSlot
	if l != nil && strings.TrimSpace(req.Session) != "" {
		slot = l.getOrCreateSlot(req.Session)
		slot.mu.Lock()
		defer slot.mu.Unlock()
	}

	alreadyDelivered := func(e memsrc.Entry) bool {
		if slot == nil {
			return false
		}
		if e.ID != "" && slot.delivered[e.ID] {
			return true
		}
		if nt := normalizeHubMemoryLine(e.Text); nt != "" && slot.normTexts[nt] {
			return true
		}
		return false
	}
	commitDelivered := func(e memsrc.Entry) {
		if slot == nil {
			return
		}
		if e.ID != "" {
			slot.delivered[e.ID] = true
		}
		if nt := normalizeHubMemoryLine(e.Text); nt != "" {
			slot.normTexts[nt] = true
		}
	}

	// Empty tag AND empty project: return most important undelivered entries within maxBytes (mirrors Hub mostImportantWithin).
	if len(terms) == 0 && projSlug == "" && projName == "" {
		left := maxBytes
		for _, e := range req.Pool {
			if e.Status != "" && e.Status != "active" {
				continue
			}
			if !vis(e) {
				continue
			}
			if alreadyDelivered(e) {
				res.SkippedByLedger++
				continue
			}
			text := strings.TrimSpace(e.Text)
			if text == "" {
				continue
			}
			res.CandidatesBeforePack++
			if len(text) > left {
				res.TruncatedByBudget++
				continue
			}
			left -= len(text)
			res.UsedBytes += len(text)
			res.Hits = append(res.Hits, e)
			res.Lines = append(res.Lines, fmt.Sprintf("- [%s] %s", e.ID, text))
			commitDelivered(e)
			if left == 0 {
				break
			}
		}
		if len(res.Lines) > 0 {
			res.Text = strings.Join(res.Lines, "\n") + "\n"
		}
		return res
	}

	type scored struct {
		e            memsrc.Entry
		fullMatch    bool
		matchedTerms int
		score        int
		order        int
	}
	var cands []scored
	hasActiveProject := projSlug != "" || projName != ""

	for i, e := range req.Pool {
		if e.Status != "" && e.Status != "active" {
			continue
		}
		if !vis(e) {
			continue
		}
		if alreadyDelivered(e) {
			res.SkippedByLedger++
			continue
		}
		matchesProj := false
		if hasActiveProject {
			hasScope, matched := hubEntryProjectMatch(hubRecallSubjects(e), projSlug, projName)
			if hasScope && !matched {
				res.ExcludedByProject++
				continue
			}
			matchesProj = matched
		}
		projectBoost := 0
		if matchesProj {
			projectBoost = hubProjectRecallBoost
		}
		if len(terms) == 0 {
			cands = append(cands, scored{
				e:         e,
				fullMatch: true,
				score:     e.Rank + projectBoost,
				order:     len(req.Pool) - 1 - i,
			})
			continue
		}
		m, subj, exact := hubRecallScore(e, terms)
		if m == 0 {
			continue
		}
		cands = append(cands, scored{
			e:            e,
			fullMatch:    m == len(terms),
			matchedTerms: m,
			score:        exact*40 + subj*15 + m*10 + e.Rank + projectBoost,
			order:        len(req.Pool) - 1 - i,
		})
	}
	res.CandidatesBeforePack = len(cands)
	if len(cands) == 0 {
		return res
	}

	// Exact Hub sort order (no R_ctx, no sort-key promotion):
	// fullMatch DESC -> matchedTerms DESC -> score DESC -> rank DESC -> order DESC.
	slices.SortStableFunc(cands, func(x, y scored) int {
		if x.fullMatch != y.fullMatch {
			if x.fullMatch {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(y.matchedTerms, x.matchedTerms); c != 0 {
			return c
		}
		if c := cmp.Compare(y.score, x.score); c != 0 {
			return c
		}
		if c := cmp.Compare(y.e.Rank, x.e.Rank); c != 0 {
			return c
		}
		return cmp.Compare(y.order, x.order)
	})

	left := maxBytes
	for _, c := range cands {
		if alreadyDelivered(c.e) {
			res.SkippedByLedger++
			continue
		}
		text := strings.TrimSpace(c.e.Text)
		if text == "" {
			continue
		}
		if len(text) > left {
			res.TruncatedByBudget++
			continue
		}
		left -= len(text)
		res.UsedBytes += len(text)
		res.Hits = append(res.Hits, c.e)
		res.Lines = append(res.Lines, fmt.Sprintf("- [%s] %s", c.e.ID, text))
		commitDelivered(c.e)
		if left == 0 {
			break
		}
	}
	if len(res.Lines) > 0 {
		res.Text = strings.Join(res.Lines, "\n") + "\n"
	}
	return res
}

// --- Arm-0 vs Arm-V8 Turn Replay Helpers for hardeval car-preflight & delivery-replay ---

// hubWithinTurnDupCounts breaks down duplicate deliveries observed within a single turn across channels and recall calls.
type hubWithinTurnDupCounts struct {
	StandingInRecall  int `json:"standing_in_recall"`
	EntityInRecall    int `json:"entity_in_recall"`
	CrossCallInRecall int `json:"cross_call_in_recall"`
	Total             int `json:"total"`
}

func (a *hubWithinTurnDupCounts) Add(b hubWithinTurnDupCounts) {
	a.StandingInRecall += b.StandingInRecall
	a.EntityInRecall += b.EntityInRecall
	a.CrossCallInRecall += b.CrossCallInRecall
	a.Total += b.Total
}

// hubRecallArm0PerCallStats measures raw per-call duplicate counts that Hub 0.7.0 (stateless decisions_query)
// emits within a single turn across standing, entity section, and multiple tag calls.
func hubRecallArm0PerCallStats(
	pool []memsrc.Entry,
	tags []string,
	visible func(memsrc.Entry) bool,
	standIDs, standTexts map[string]bool,
	entHits []memsrc.Entry,
	maxBytes int,
) (dup hubWithinTurnDupCounts, maxCallBytes int) {
	if len(tags) == 0 || maxBytes <= 0 {
		return dup, 0
	}
	entIDs := make(map[string]bool, len(entHits))
	entTexts := make(map[string]bool, len(entHits))
	for _, e := range entHits {
		if e.ID != "" {
			entIDs[e.ID] = true
		}
		if nt := normalizeHubMemoryLine(e.Text); nt != "" {
			entTexts[nt] = true
		}
	}
	priorRecallIDs := map[string]bool{}
	priorRecallTexts := map[string]bool{}
	for _, rawTag := range tags {
		_, callHits := hubRecall(pool, []string{rawTag}, visible, maxBytes)
		callBytes := 0
		for _, h := range callHits {
			txt := strings.TrimSpace(h.Text)
			callBytes += len(txt)
			nt := normalizeHubMemoryLine(txt)
			isStand := standIDs[h.ID] || (nt != "" && standTexts[nt])
			isEnt := !isStand && (entIDs[h.ID] || (nt != "" && entTexts[nt]))
			isCross := !isStand && !isEnt && (priorRecallIDs[h.ID] || (nt != "" && priorRecallTexts[nt]))
			switch {
			case isStand:
				dup.StandingInRecall++
				dup.Total++
			case isEnt:
				dup.EntityInRecall++
				dup.Total++
			case isCross:
				dup.CrossCallInRecall++
				dup.Total++
			}
		}
		for _, h := range callHits {
			if h.ID != "" {
				priorRecallIDs[h.ID] = true
			}
			if nt := normalizeHubMemoryLine(h.Text); nt != "" {
				priorRecallTexts[nt] = true
			}
		}
		if callBytes > maxCallBytes {
			maxCallBytes = callBytes
		}
	}
	return dup, maxCallBytes
}

// hubArmV8TurnResult holds the Arm-V8 (turn dedup ledger + unified project match + cross-channel dedup) replay output for one turn.
type hubArmV8TurnResult struct {
	Context        hubTurnContextResult
	CallResults    []hubRecallCallResult
	RecallHits     []memsrc.Entry
	RecallText     string
	RecallBytes    int
	MaxCallBytes   int
	TurnTier1Bytes int
	DupCounts      hubWithinTurnDupCounts
	CallTagTraces  []hubRecallTagTrace
}

// hubReplayTurnArmV8 runs one turn under Arm-V8:
//   - Unified Context() dedup: standing -> entity section (<=1,536 B, deduped)
//   - TurnRecallLedger seeded from Context(), each decisions_query keeps unchanged maxBytes (3,072 B)
//   - Unified entryProjectMatch when explicitProject (or leader bound project) is provided
//
// Also independently verifies within-turn duplicate counts across all delivered entries (guaranteed 0).
func hubReplayTurnArmV8(
	session string,
	pool []memsrc.Entry,
	visible func(memsrc.Entry) bool,
	extraStandingIDs, extraStandingTexts []string,
	query string,
	tags []string,
	explicitProject string,
	tierOf func(memsrc.Entry) string,
	maxBytes int,
) hubArmV8TurnResult {
	return hubReplayTurnArmV8WithSNR(session, pool, visible, extraStandingIDs, extraStandingTexts, query, tags, explicitProject, tierOf, maxBytes, nil)
}

// hubReplayTurnArmV8WithSNR runs hubReplayTurnArmV8 with an optional explicit override for the
// tiered SNR recall selector (nil follows PERSONA_MEMRECALL_SNR from the environment).
func hubReplayTurnArmV8WithSNR(
	session string,
	pool []memsrc.Entry,
	visible func(memsrc.Entry) bool,
	extraStandingIDs, extraStandingTexts []string,
	query string,
	tags []string,
	explicitProject string,
	tierOf func(memsrc.Entry) string,
	maxBytes int,
	snrEnabled *bool,
) hubArmV8TurnResult {
	if maxBytes <= 0 {
		maxBytes = hubRecallMaxBytes
	}
	if visible == nil {
		visible = hubVisible
	}
	if tierOf == nil {
		tierOf = func(e memsrc.Entry) string { return classifyPoolEntryTier(e, nil, nil) }
	}
	ledger := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	ctxRes := hubAssembleTurnContext(hubTurnContextRequest{
		Session:            session,
		EntryPoint:         hubEntryPointMain,
		Query:              query,
		ExtraStandingIDs:   extraStandingIDs,
		ExtraStandingTexts: extraStandingTexts,
		Pool:               pool,
		Visible:            visible,
		EntityMaxBytes:     hubMainEntityMaxBytes,
	}, ledger)

	// Independent duplicate-audit sets to verify zero within-turn repeats empirically.
	standIDs := map[string]bool{}
	standTexts := map[string]bool{}
	for _, e := range ctxRes.StandingEntries {
		if e.ID != "" {
			standIDs[e.ID] = true
		}
		if nt := normalizeHubMemoryLine(e.Text); nt != "" {
			standTexts[nt] = true
		}
	}
	for _, id := range extraStandingIDs {
		if id = strings.TrimSpace(id); id != "" {
			standIDs[id] = true
		}
	}
	for _, raw := range extraStandingTexts {
		s := strings.TrimPrefix(strings.TrimSpace(raw), "- ")
		if nt := normalizeHubMemoryLine(s); nt != "" {
			standTexts[nt] = true
		}
	}
	entIDs := map[string]bool{}
	entTexts := map[string]bool{}
	for _, e := range ctxRes.EntityEntries {
		if e.ID != "" {
			entIDs[e.ID] = true
		}
		if nt := normalizeHubMemoryLine(e.Text); nt != "" {
			entTexts[nt] = true
		}
	}

	out := hubArmV8TurnResult{
		Context:       ctxRes,
		CallResults:   make([]hubRecallCallResult, 0, len(tags)),
		CallTagTraces: make([]hubRecallTagTrace, 0, len(tags)),
	}
	var allLines []string
	seenRecallIDs := map[string]bool{}
	seenRecallTexts := map[string]bool{}

	for tagIdx, rawTag := range tags {
		terms := hubRecallTerms(rawTag)
		callRes := ledger.RecallWithLedger(hubRecallRequest{
			Session:         session,
			EntryPoint:      hubEntryPointMain,
			Tag:             rawTag,
			ExplicitProject: explicitProject,
			Pool:            pool,
			Visible:         visible,
			MaxBytes:        maxBytes,
			SNREnabled:      snrEnabled,
		})
		out.CallResults = append(out.CallResults, callRes)
		if callRes.UsedBytes > out.MaxCallBytes {
			out.MaxCallBytes = callRes.UsedBytes
		}
		tt := hubRecallTagTrace{
			TagIndex:        tagIdx,
			TermCount:       len(terms),
			CandidatesTotal: callRes.CandidatesBeforePack,
			SelectedCount:   len(callRes.Hits),
			UsedBytes:       callRes.UsedBytes,
			TruncatedCount:  callRes.TruncatedByBudget,
		}
		for _, h := range callRes.Hits {
			txt := strings.TrimSpace(h.Text)
			nt := normalizeHubMemoryLine(txt)
			switch {
			case standIDs[h.ID] || (nt != "" && standTexts[nt]):
				out.DupCounts.StandingInRecall++
				out.DupCounts.Total++
			case entIDs[h.ID] || (nt != "" && entTexts[nt]):
				out.DupCounts.EntityInRecall++
				out.DupCounts.Total++
			case seenRecallIDs[h.ID] || (nt != "" && seenRecallTexts[nt]):
				out.DupCounts.CrossCallInRecall++
				out.DupCounts.Total++
			}
			if h.ID != "" {
				seenRecallIDs[h.ID] = true
			}
			if nt != "" {
				seenRecallTexts[nt] = true
			}
			if tierOf(h) == poolTierC {
				tt.TierCSelected++
				tt.TierCBytes += len(txt)
			}
			out.RecallHits = append(out.RecallHits, h)
			out.RecallBytes += len(txt)
		}
		if tt.SelectedCount > 0 {
			tt.TierCShare = float64(tt.TierCSelected) / float64(tt.SelectedCount)
		}
		if tt.UsedBytes > 0 {
			tt.TierCBytesShare = float64(tt.TierCBytes) / float64(tt.UsedBytes)
		}
		out.CallTagTraces = append(out.CallTagTraces, tt)
		allLines = append(allLines, callRes.Lines...)
	}
	out.TurnTier1Bytes = ledger.SessionTier1Bytes(session)
	if len(allLines) > 0 {
		out.RecallText = strings.Join(allLines, "\n") + "\n"
	}
	return out
}

// loadProjectMapFile loads an optional JSON mapping incident_id -> explicit project slug for evaluation.
func loadProjectMapFile(path string) (map[string]string, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read -project-map %s: %w", p, err)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse -project-map %s: %w", p, err)
	}
	return out, nil
}

// carPreflightArmDelta summarizes Arm-V8 minus Arm-0 delivery and deduplication deltas.
type carPreflightArmDelta struct {
	DeltaEDR             float64            `json:"delta_edr"`
	DeltaPDR5            float64            `json:"delta_pdr_at_5"`
	DeltaPDR10           float64            `json:"delta_pdr_at_10"`
	DeltaMRRDelivery     float64            `json:"delta_mrr_delivery"`
	DeltaSNRLines        float64            `json:"delta_snr_lines"`
	WithinTurnDupDropped int                `json:"within_turn_dup_dropped"`
	PerFacetEDRDelta     map[string]float64 `json:"per_facet_edr_delta,omitempty"`
}

func computeCarPreflightArmDelta(arm0, armV8 *RankAwareDeliveryMetrics, dup0, dupV8 *hubWithinTurnDupCounts) *carPreflightArmDelta {
	if arm0 == nil && armV8 == nil && dup0 == nil && dupV8 == nil {
		return nil
	}
	d := &carPreflightArmDelta{}
	if dup0 != nil && dupV8 != nil {
		d.WithinTurnDupDropped = dup0.Total - dupV8.Total
	}
	if arm0 != nil && armV8 != nil {
		d.DeltaEDR = armV8.EDR - arm0.EDR
		d.DeltaPDR5 = armV8.PDR5 - arm0.PDR5
		d.DeltaPDR10 = armV8.PDR10 - arm0.PDR10
		d.DeltaMRRDelivery = armV8.MRRDelivery - arm0.MRRDelivery
		d.DeltaSNRLines = armV8.SNRLines - arm0.SNRLines
		if len(arm0.ByFacet) > 0 || len(armV8.ByFacet) > 0 {
			d.PerFacetEDRDelta = map[string]float64{}
			for f, m0 := range arm0.ByFacet {
				d.PerFacetEDRDelta[f] = armV8.ByFacet[f].EDR - m0.EDR
			}
			for f, m8 := range armV8.ByFacet {
				if _, ok := d.PerFacetEDRDelta[f]; !ok {
					d.PerFacetEDRDelta[f] = m8.EDR
				}
			}
		}
	}
	return d
}
