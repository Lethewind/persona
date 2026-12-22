package rulebook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

// Service orchestrates stateless managed-rulebook reads, curation, budget checks, writes, and imports
// directly against the Hub assistant_entries ledger with an in-memory short read cache.
type Service struct {
	Client          hubapi.RulebookClient
	Model           model.Model // optional small model for Tier 3 semantic dedup; nil degrades to Tier 1+2
	Cache           *Cache
	Loc             *time.Location
	Now             func() time.Time
	SectionMaxLines map[string]int // optional per-section line budgets
	SectionMaxBytes map[string]int // optional per-section byte budgets
	Logf            func(format string, args ...any)
}

// NewService constructs a rulebook Service backed by client with an in-memory short cache.
func NewService(client hubapi.RulebookClient, m model.Model, loc *time.Location) *Service {
	if loc == nil {
		loc = time.Local
	}
	return &Service{
		Client: client,
		Model:  m,
		Cache:  NewCache(DefaultCacheTTL),
		Loc:    loc,
		Now:    time.Now,
	}
}

func (s *Service) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) loc() *time.Location {
	if s != nil && s.Loc != nil {
		return s.Loc
	}
	return time.UTC
}

// InvalidateCache immediately drops cached rulebook entries (empty slug clears all rulebooks).
func (s *Service) InvalidateCache(rulebook string) {
	if s == nil || s.Cache == nil {
		return
	}
	s.Cache.Invalidate(rulebook)
}

// CachedActiveSnapshot returns a read-only in-memory snapshot of active managed rules from s.Cache
// along with the cache's monotonic version (zero Hub RPCs, zero disk files).
func (s *Service) CachedActiveSnapshot() ([]ActiveRuleSnapshot, uint64) {
	if s == nil || s.Cache == nil {
		return nil, 0
	}
	return s.Cache.ActiveSnapshot()
}

// CacheVersion returns the monotonic version of s.Cache (0 when uninitialized).
func (s *Service) CacheVersion() uint64 {
	if s == nil || s.Cache == nil {
		return 0
	}
	return s.Cache.Version()
}

// ListRulebooks returns all Hub-configured managed rulebooks (cached briefly in memory).
func (s *Service) ListRulebooks(ctx context.Context) ([]Config, error) {
	if s == nil || s.Client == nil {
		return nil, ErrClientUnavailable
	}
	if s.Cache != nil {
		if rbs, ok := s.Cache.GetRulebooks(); ok {
			return rbs, nil
		}
	}
	rbs, err := s.Client.Rulebooks(ctx)
	if err != nil {
		return nil, err
	}
	if s.Cache != nil {
		s.Cache.SetRulebooks(rbs)
	}
	return cloneConfigs(rbs), nil
}

func (s *Service) resolveConfig(ctx context.Context, slug string, fallback *Config) (Config, error) {
	slug = strings.TrimSpace(slug)
	if !ValidSlug(slug) {
		return Config{}, fmt.Errorf("%w: invalid rulebook slug %q", ErrInvalidInput, slug)
	}
	rbs, err := s.ListRulebooks(ctx)
	if err != nil {
		if fallback != nil && (errors.Is(err, hubapi.ErrWaitingHub) || errors.Is(err, ErrClientUnavailable)) {
			cfg := *fallback
			if cfg.Slug == "" {
				cfg.Slug = slug
			}
			return cfg, nil
		}
		return Config{}, err
	}
	for _, rb := range rbs {
		if strings.TrimSpace(rb.Slug) == slug {
			return rb, nil
		}
	}
	if fallback != nil {
		cfg := *fallback
		if cfg.Slug == "" {
			cfg.Slug = slug
		}
		return cfg, nil
	}
	return Config{}, fmt.Errorf("%w: %q", ErrRulebookNotFound, slug)
}

func (s *Service) fetchEntries(ctx context.Context, slug, status string, bypassCache bool) ([]hubapi.LedgerEntry, error) {
	if s == nil || s.Client == nil {
		return nil, ErrClientUnavailable
	}
	if status == "" {
		status = "all"
	}
	if !bypassCache && s.Cache != nil {
		if cached, ok := s.Cache.GetEntries(slug, status); ok {
			return cached, nil
		}
	}
	entries, err := s.Client.LedgerRaw(ctx, hubapi.LedgerQuery{
		Type:   "rule",
		Tag:    hubapi.RulebookTagPrefix + slug,
		Status: status,
	})
	if err != nil {
		return nil, err
	}
	filtered := make([]hubapi.LedgerEntry, 0, len(entries))
	for _, e := range entries {
		if e.Type != "rule" {
			continue
		}
		if e.RulebookSlug() != slug {
			continue
		}
		filtered = append(filtered, e)
	}
	if s.Cache != nil {
		s.Cache.SetEntries(slug, status, filtered)
	}
	return filtered, nil
}

// GetRulebook returns the active rules, summary counts, and budget status for one managed rulebook.
func (s *Service) GetRulebook(ctx context.Context, slug string) (ListResult, error) {
	return s.List(ctx, ListOptions{Rulebook: slug, Status: "active"})
}

// DiscoverFromLedger scans Hub assistant_entries (type=rule, status=all) to discover managed rulebook entries
// when assistant.rulebooks.list is not yet available on the Hub, enabling read-only degraded rendering.
func (s *Service) DiscoverFromLedger(ctx context.Context) ([]Config, map[string][]hubapi.LedgerEntry, error) {
	if s == nil || s.Client == nil {
		return nil, nil, ErrClientUnavailable
	}
	all, err := s.Client.LedgerRaw(ctx, hubapi.LedgerQuery{
		Type:   "rule",
		Status: "all",
	})
	if err != nil {
		return nil, nil, err
	}
	bySlug := map[string][]hubapi.LedgerEntry{}
	for _, e := range all {
		if e.Type != "rule" {
			continue
		}
		slug := e.RulebookSlug()
		if slug == "" {
			continue
		}
		bySlug[slug] = append(bySlug[slug], e)
	}
	slugs := make([]string, 0, len(bySlug))
	for slug := range bySlug {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	configs := make([]Config, 0, len(slugs))
	for _, slug := range slugs {
		entries := bySlug[slug]
		seenGroup := map[string]bool{}
		var groups []string
		for _, e := range entries {
			g := EffectiveGroup(e)
			if g != "" && !seenGroup[g] {
				seenGroup[g] = true
				groups = append(groups, g)
			}
		}
		sort.Strings(groups)
		configs = append(configs, Config{
			Slug:     slug,
			Title:    slug,
			Groups:   groups,
			MaxLines: DefaultMaxLines,
			MaxBytes: DefaultMaxBytes,
		})
	}
	return configs, bySlug, nil
}

// BuildEntryChain locates entryID in views, walks its bidirectional supersede chain (newest first, cycle-safe),
// and returns the currently active head entry for the same rule key if one exists.
func BuildEntryChain(views []EntryView, entryID string) (target EntryView, chain []EntryView, activeHead *EntryView, ok bool) {
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return EntryView{}, nil, nil, false
	}
	byID := make(map[string]EntryView, len(views))
	for _, v := range views {
		byID[v.ID] = v
	}
	target, ok = byID[entryID]
	if !ok {
		return EntryView{}, nil, nil, false
	}
	// Walk forward to the newest successor along SupersededBy.
	head := target
	fwdSeen := map[string]bool{head.ID: true}
	for head.SupersededBy != "" && !fwdSeen[head.SupersededBy] {
		next, exists := byID[head.SupersededBy]
		if !exists {
			break
		}
		fwdSeen[next.ID] = true
		head = next
	}
	// Walk backward along Supersedes to assemble newest-first history chain.
	backSeen := map[string]bool{}
	cur := head
	for cur.ID != "" && !backSeen[cur.ID] {
		backSeen[cur.ID] = true
		chain = append(chain, cur)
		if cur.Supersedes == "" {
			break
		}
		prev, exists := byID[cur.Supersedes]
		if !exists {
			break
		}
		cur = prev
	}
	// Locate current active head for the same key (if any).
	if target.Key != "" {
		for i := range views {
			if views[i].Status == "active" && views[i].Key == target.Key {
				cp := views[i]
				activeHead = &cp
				break
			}
		}
	}
	return target, chain, activeHead, true
}

// EntryChain resolves an entry and its full bidirectional supersede chain (newest first) within a rulebook.
// When slug is empty, configured rulebooks are searched in order to support deep links by bare entry ID.
func (s *Service) EntryChain(ctx context.Context, slug, entryID string) (Config, EntryView, []EntryView, *EntryView, error) {
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return Config{}, EntryView{}, nil, nil, fmt.Errorf("%w: entry id is required", ErrInvalidInput)
	}
	slug = strings.TrimSpace(slug)
	if slug != "" {
		cfg, err := s.resolveConfig(ctx, slug, nil)
		if err != nil {
			return Config{}, EntryView{}, nil, nil, err
		}
		all, err := s.fetchEntries(ctx, cfg.Slug, "all", false)
		if err != nil {
			return Config{}, EntryView{}, nil, nil, err
		}
		views := BuildEntryViews(all, s.now())
		target, chain, activeHead, ok := BuildEntryChain(views, entryID)
		if !ok {
			return Config{}, EntryView{}, nil, nil, fmt.Errorf("%w: entry %q in rulebook %q", ErrTargetNotFound, entryID, cfg.Slug)
		}
		return cfg, target, chain, activeHead, nil
	}
	rbs, err := s.ListRulebooks(ctx)
	if err != nil {
		return Config{}, EntryView{}, nil, nil, err
	}
	for _, cfg := range rbs {
		all, ferr := s.fetchEntries(ctx, cfg.Slug, "all", false)
		if ferr != nil {
			return Config{}, EntryView{}, nil, nil, ferr
		}
		views := BuildEntryViews(all, s.now())
		if target, chain, activeHead, ok := BuildEntryChain(views, entryID); ok {
			return cfg, target, chain, activeHead, nil
		}
	}
	return Config{}, EntryView{}, nil, nil, fmt.Errorf("%w: entry %q", ErrTargetNotFound, entryID)
}

// List returns filtered entries, summary counts, and current budget metrics for one rulebook.
func (s *Service) List(ctx context.Context, opts ListOptions) (ListResult, error) {
	cfg, err := s.resolveConfig(ctx, opts.Rulebook, nil)
	if err != nil {
		return ListResult{}, err
	}
	all, err := s.fetchEntries(ctx, cfg.Slug, "all", opts.BypassCache)
	if err != nil {
		return ListResult{}, err
	}
	budget := EffectiveBudget(cfg, s.SectionMaxLines, s.SectionMaxBytes)
	return ListFromEntries(cfg, all, opts, budget, s.now()), nil
}

// ListFromEntries filters, sorts, counts, and evaluates budget metrics over an already-fetched rulebook entry set.
func ListFromEntries(cfg Config, all []hubapi.LedgerEntry, opts ListOptions, budget Budget, now time.Time) ListResult {
	if now.IsZero() {
		now = time.Now()
	}
	views := BuildEntryViews(all, now)

	var activeEntries []hubapi.LedgerEntry
	var activeCount, historyCount, reviewDueCount, expiringSoonCount int
	for i, v := range views {
		if v.Status == "active" {
			activeCount++
			activeEntries = append(activeEntries, all[i])
			if v.ReviewDue {
				reviewDueCount++
			}
			if v.ExpiringSoon {
				expiringSoonCount++
			}
		} else {
			historyCount++
		}
	}

	rendered, budgetRep := EvaluateBudget(cfg, activeEntries, strings.TrimSpace(opts.Group), budget, now)

	wantStatus := strings.ToLower(strings.TrimSpace(opts.Status))
	if wantStatus == "" {
		wantStatus = "active"
	}
	wantGroup := strings.TrimSpace(opts.Group)
	wantQuery := strings.ToLower(strings.TrimSpace(opts.Query))
	var expCutoff time.Time
	if opts.ExpiringDays > 0 {
		expCutoff = now.AddDate(0, 0, opts.ExpiringDays)
	}

	matched := make([]EntryView, 0, len(views))
	for _, v := range views {
		switch wantStatus {
		case "all":
		case "history":
			if v.Status == "active" {
				continue
			}
		default:
			if v.Status != wantStatus {
				continue
			}
		}
		if wantGroup != "" && !strings.EqualFold(v.Group, wantGroup) {
			continue
		}
		if opts.ReviewDueOnly && !v.ReviewDue {
			continue
		}
		if !expCutoff.IsZero() && (v.ExpiresAt == nil || v.ExpiresAt.IsZero() || v.ExpiresAt.After(expCutoff)) {
			continue
		}
		if wantQuery != "" {
			hay := strings.ToLower(v.Key + "\n" + v.Group + "\n" + v.Text + "\n" + v.CompactText + "\n" + v.ProvenanceNote + "\n" + v.UntilCondition)
			if !strings.Contains(hay, wantQuery) {
				continue
			}
		}
		matched = append(matched, v)
	}

	// Deterministic ordering for output: active by priority desc/key asc, history by timestamp desc.
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].Status == "active" && matched[j].Status == "active" {
			if matched[i].Group != matched[j].Group {
				return groupRank(cfg.Groups, matched[i].Group) < groupRank(cfg.Groups, matched[j].Group)
			}
			if matched[i].Priority != matched[j].Priority {
				return matched[i].Priority > matched[j].Priority
			}
			if matched[i].Key != matched[j].Key {
				return matched[i].Key < matched[j].Key
			}
			return matched[i].ID < matched[j].ID
		}
		if !matched[i].At.Equal(matched[j].At) {
			return matched[i].At.After(matched[j].At)
		}
		return matched[i].ID > matched[j].ID
	})

	return ListResult{
		Rulebook:          cfg,
		Entries:           matched,
		ActiveCount:       activeCount,
		HistoryCount:      historyCount,
		ReviewDueCount:    reviewDueCount,
		ExpiringSoonCount: expiringSoonCount,
		Budget:            budgetRep,
		Revision:          len(all),
		RenderedSHA256:    rendered.ActiveSHA256,
	}
}

// Render renders a rulebook's deterministic active view (and optional archived history) directly from Hub entries.
func (s *Service) Render(ctx context.Context, slug string, includeHistory bool) (RenderResult, error) {
	cfg, err := s.resolveConfig(ctx, slug, nil)
	if err != nil {
		return RenderResult{}, err
	}
	status := "active"
	if includeHistory {
		status = "all"
	}
	entries, err := s.fetchEntries(ctx, cfg.Slug, status, false)
	if err != nil {
		return RenderResult{}, err
	}
	return RenderActive(cfg, entries, RenderOptions{
		Revision:       len(entries),
		Now:            s.now(),
		IncludeHistory: includeHistory,
	}), nil
}

// Upsert validates, deduplicates (Tier 1 -> Tier 2 -> optional Tier 3), checks hard section/global budgets,
// and writes a managed rulebook rule via Hub assistant.entries.write with single 409 conflict retry.
func (s *Service) Upsert(ctx context.Context, req UpsertRequest) (UpsertResult, error) {
	return s.upsertWithConfig(ctx, req, nil, nil, false)
}

func (s *Service) upsertWithConfig(ctx context.Context, req UpsertRequest, fallbackCfg *Config, virtualActive []hubapi.LedgerEntry, useVirtual bool) (UpsertResult, error) {
	// Step 1: Validate fields and intercept any credentials/secrets before touching network or models.
	slug := strings.TrimSpace(req.Rulebook)
	if !ValidSlug(slug) {
		return UpsertResult{}, fmt.Errorf("%w: invalid rulebook slug %q", ErrInvalidInput, req.Rulebook)
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return UpsertResult{}, fmt.Errorf("%w: text is required", ErrInvalidInput)
	}
	if len([]rune(text)) > 4000 {
		return UpsertResult{}, fmt.Errorf("%w: text exceeds 4000 characters", ErrInvalidInput)
	}
	compact := strings.TrimSpace(req.CompactText)
	quote := strings.TrimSpace(req.Quote)
	prov := strings.TrimSpace(req.ProvenanceNote)
	until := strings.TrimSpace(req.UntilCondition)
	note := strings.TrimSpace(req.SupersedeNote)
	if len([]rune(until)) > 120 {
		return UpsertResult{}, fmt.Errorf("%w: until_condition exceeds 120 characters", ErrInvalidInput)
	}
	for _, field := range []string{text, compact, quote, prov, until, note} {
		if field != "" && verify.Secret(field) {
			return UpsertResult{}, ErrSecretDetected
		}
	}
	priority := req.Priority
	if priority == 0 {
		priority = DefaultPriority
	}
	if priority < 1 || priority > 100 {
		return UpsertResult{}, fmt.Errorf("%w: priority %d must be between 1 and 100", ErrInvalidInput, priority)
	}
	expiresAt, err := ParseExpiry(req.ExpiresAt, s.loc())
	if err != nil {
		return UpsertResult{}, err
	}
	reviewBy, err := ValidateReviewBy(req.ReviewBy)
	if err != nil {
		return UpsertResult{}, err
	}
	key := strings.TrimSpace(req.Key)
	if key != "" && !ValidKey(key) {
		return UpsertResult{}, fmt.Errorf("%w: key %q must match ^[a-z0-9][a-z0-9._-]{1,79}$", ErrInvalidInput, key)
	}

	// Step 2: Resolve rulebook config and current active entries.
	var cfg Config
	if useVirtual && fallbackCfg != nil {
		cfg = *fallbackCfg
		if cfg.Slug == "" {
			cfg.Slug = slug
		}
	} else {
		cfg, err = s.resolveConfig(ctx, slug, fallbackCfg)
		if err != nil {
			return UpsertResult{}, err
		}
	}
	group, err := normalizeGroup(cfg, req.Group)
	if err != nil {
		return UpsertResult{}, err
	}

	var active []hubapi.LedgerEntry
	if useVirtual {
		active = cloneEntries(virtualActive)
	} else {
		rawActive, err := s.fetchEntries(ctx, cfg.Slug, "active", false)
		if err != nil {
			return UpsertResult{}, err
		}
		active = filterActive(rawActive, s.now())
	}

	plan, err := s.planUpsert(ctx, cfg, active, upsertNormalized{
		Slug:             cfg.Slug,
		Key:              key,
		Group:            group,
		Text:             text,
		CompactText:      compact,
		Priority:         priority,
		ExplicitPriority: req.Priority != 0,
		Quote:            quote,
		ProvenanceNote:   prov,
		ExpiresAt:        expiresAt,
		ReviewBy:         reviewBy,
		UntilCondition:   until,
		Supersedes:       strings.TrimSpace(req.Supersedes),
		ReplaceIDs:       dedupTrimmed(req.ReplaceIDs),
		SupersedeNote:    note,
		ExtID:            strings.TrimSpace(req.ExtID),
		SkipLLM:          req.SkipLLM,
		SectionMaxLines:  mergeBudgetMap(s.SectionMaxLines, req.SectionMaxLines),
		SectionMaxBytes:  mergeBudgetMap(s.SectionMaxBytes, req.SectionMaxBytes),
	})
	if err != nil {
		return plan.result, err
	}
	if plan.result.Action == ActionNoop || plan.result.Action == ActionConflict || plan.result.Action == ActionBudgetExceeded {
		return plan.result, plan.err
	}
	if req.DryRun {
		plan.result.Action = ActionDryRun
		plan.result.Message = fmt.Sprintf("dry_run: would %s rule %q in %s/%s (%d/%d lines, %d/%d bytes)",
			plan.wouldAction, plan.candidate.Rule.Key, cfg.Slug, group,
			plan.result.Budget.Lines, plan.result.Budget.MaxLines, plan.result.Budget.Bytes, plan.result.Budget.MaxBytes)
		return plan.result, nil
	}

	// Step 5: Commit to Hub with single automatic retry on 409 Conflict using current_head_id.
	idemKey := strings.TrimSpace(req.IdempotencyKey)
	if idemKey == "" {
		idemKey = deterministicIdempotencyKey(cfg.Slug, plan.candidate, plan.extraReplace)
	}
	writeReq := hubapi.LedgerWriteRequest{
		Entry:          plan.candidate,
		OwnerUIToken:   strings.TrimSpace(req.OwnerUIToken),
		CallerSession:  strings.TrimSpace(req.CallerSession),
		ReplaceIDs:     plan.extraReplace,
		ExpectedHeadID: plan.expectedHeadID,
		IdempotencyKey: idemKey,
	}

	wres, err := s.Client.WriteEntry(ctx, writeReq)
	retried := false
	var ce *hubapi.ConflictError
	if err != nil && errors.As(err, &ce) {
		// Invalidate cache and inspect the refreshed active head first; if it already matches
		// our payload, return noop cleanly without issuing a second write.
		s.InvalidateCache(cfg.Slug)
		freshRaw, ferr := s.fetchEntries(ctx, cfg.Slug, "active", true)
		if ferr != nil {
			return UpsertResult{}, err
		}
		freshActive := filterActive(freshRaw, s.now())
		headEntry, ok := findConflictHead(freshActive, ce.CurrentHeadID, plan.candidate.Rule.Key)
		if !ok {
			return UpsertResult{}, err
		}
		if sameRulePayload(headEntry, plan.candidate) && len(plan.extraReplace) == 0 {
			views := BuildEntryViews([]hubapi.LedgerEntry{headEntry}, s.now())
			ev := views[0]
			_, bRep := EvaluateBudget(cfg, freshActive, group, plan.budget, s.now())
			return UpsertResult{
				Action:          ActionNoop,
				Rulebook:        cfg.Slug,
				Entry:           &ev,
				MatchedTier:     plan.result.MatchedTier,
				Budget:          bRep,
				RetriedConflict: true,
				Message:         fmt.Sprintf("noop after conflict refresh: head %s already matches", headEntry.ID),
			}, nil
		}
		// Hub owner_ui_token is single-use and consumed on the first RPC before the ledger check.
		// Without a caller_session fallback, retrying with the spent token would fail with
		// permission_denied instead of surfacing the conflict and its current_head_id to the UI.
		if writeReq.OwnerUIToken != "" && writeReq.CallerSession == "" {
			if ce.CurrentHeadID == "" {
				ce.CurrentHeadID = headEntry.ID
			}
			return UpsertResult{}, ce
		}
		retryCandidate := cloneEntry(plan.candidate)
		retryCandidate.Supersedes = headEntry.ID
		retryExtra := removeID(plan.extraReplace, headEntry.ID)
		// Re-verify budget against the refreshed active snapshot before retrying write.
		simActive := simulateActiveSet(freshActive, headEntry.ID, retryExtra, retryCandidate)
		_, retryBudget := EvaluateBudget(cfg, simActive, group, plan.budget, s.now())
		if !retryBudget.WithinBudget {
			res := UpsertResult{
				Action:          ActionBudgetExceeded,
				Rulebook:        cfg.Slug,
				Budget:          retryBudget,
				RetriedConflict: true,
				Message:         (&BudgetExceededError{Report: retryBudget}).Error(),
			}
			return res, &BudgetExceededError{Report: retryBudget}
		}
		writeReq.Entry = retryCandidate
		writeReq.ReplaceIDs = retryExtra
		writeReq.ExpectedHeadID = headEntry.ID
		writeReq.IdempotencyKey = idemKey + "-r1"
		wres, err = s.Client.WriteEntry(ctx, writeReq)
		if err != nil {
			return UpsertResult{}, err
		}
		retried = true
		plan.candidate = retryCandidate
		plan.extraReplace = retryExtra
		plan.result.Budget = retryBudget
		if len(retryExtra) > 0 {
			plan.wouldAction = ActionConsolidated
		} else {
			plan.wouldAction = ActionSuperseded
		}
	} else if err != nil {
		return UpsertResult{}, err
	}

	// Write succeeded: invalidate local in-memory short cache immediately.
	s.InvalidateCache(cfg.Slug)

	written := wres.Entry
	if written.ID == "" {
		written.ID = wres.ID
	}
	if written.Rule == nil {
		written.Rule = plan.candidate.Rule
	}
	if written.Text == "" {
		written.Text = plan.candidate.Text
	}
	if written.Type == "" {
		written.Type = "rule"
	}
	if written.Status == "" {
		written.Status = "active"
	}
	if written.Supersedes == "" {
		written.Supersedes = plan.candidate.Supersedes
	}
	if written.At.IsZero() {
		written.At = s.now()
	}
	ev := BuildEntryViews([]hubapi.LedgerEntry{written}, s.now())[0]

	res := plan.result
	res.Action = plan.wouldAction
	res.Entry = &ev
	res.Supersedes = written.Supersedes
	res.ReplacedIDs = plan.extraReplace
	res.RetriedConflict = retried
	res.Message = fmt.Sprintf("%s rule %s (key=%s, group=%s, lines=%d/%d, bytes=%d/%d)",
		res.Action, ev.ID, ev.Key, ev.Group, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
	return res, nil
}

type upsertNormalized struct {
	Slug             string
	Key              string
	Group            string
	Text             string
	CompactText      string
	Priority         int
	ExplicitPriority bool
	Quote            string
	ProvenanceNote   string
	ExpiresAt        *time.Time
	ReviewBy         string
	UntilCondition   string
	Supersedes       string
	ReplaceIDs       []string
	SupersedeNote    string
	ExtID            string
	SkipLLM          bool
	SectionMaxLines  map[string]int
	SectionMaxBytes  map[string]int
}

type upsertPlan struct {
	candidate      hubapi.LedgerEntry
	extraReplace   []string
	expectedHeadID string
	wouldAction    string
	budget         Budget
	result         UpsertResult
	err            error
}

func (s *Service) planUpsert(ctx context.Context, cfg Config, active []hubapi.LedgerEntry, in upsertNormalized) (upsertPlan, error) {
	now := s.now()
	budget := EffectiveBudget(cfg, in.SectionMaxLines, in.SectionMaxBytes)
	byID := make(map[string]hubapi.LedgerEntry, len(active))
	for _, e := range active {
		byID[e.ID] = e
	}

	// Validate explicit replace_ids against active entries.
	for _, rid := range in.ReplaceIDs {
		if _, ok := byID[rid]; !ok {
			return upsertPlan{}, fmt.Errorf("%w: replace_ids entry %q is not active in %q", ErrTargetNotFound, rid, cfg.Slug)
		}
	}

	candidateEffective := in.Text
	if in.CompactText != "" {
		candidateEffective = in.CompactText
	}
	candNorm := norm.Q(candidateEffective)

	buildCandidate := func(key, supersedes string) hubapi.LedgerEntry {
		if key == "" {
			key = deriveRuleKey(in.Group, candidateEffective)
		}
		return hubapi.LedgerEntry{
			Type:       "rule",
			Text:       in.Text,
			Quote:      in.Quote,
			RelayedVia: []string{},
			At:         now,
			ExpiresAt:  in.ExpiresAt,
			Supersedes: supersedes,
			Trust:      "agent",
			Status:     "active",
			By:         "enkeep",
			Tags:       []string{hubapi.RulebookTagPrefix + cfg.Slug},
			Scope:      cfg.Scope,
			ExtID:      in.ExtID,
			Rule: &hubapi.LedgerRule{
				Rulebook:       cfg.Slug,
				Key:            key,
				Group:          in.Group,
				Priority:       in.Priority,
				CompactText:    in.CompactText,
				ReviewBy:       in.ReviewBy,
				UntilCondition: in.UntilCondition,
				SupersedeNote:  in.SupersedeNote,
				ProvenanceNote: in.ProvenanceNote,
			},
		}
	}

	noopResult := func(existing hubapi.LedgerEntry, tier string, llmUsed bool) upsertPlan {
		ev := BuildEntryViews([]hubapi.LedgerEntry{existing}, now)[0]
		_, bRep := EvaluateBudget(cfg, active, in.Group, budget, now)
		return upsertPlan{
			budget: budget,
			result: UpsertResult{
				Action:      ActionNoop,
				Rulebook:    cfg.Slug,
				Entry:       &ev,
				MatchedTier: tier,
				LLMUsed:     llmUsed,
				Budget:      bRep,
				Message:     fmt.Sprintf("noop (%s): identical active rule %s (key=%s) already exists", tier, existing.ID, EffectiveKey(existing)),
			},
		}
	}

	var matchedEntry *hubapi.LedgerEntry
	matchedTier := ""
	llmUsed := false
	llmDegraded := false
	llmDegradeReason := ""

	// Tier 1a: explicit supersedes target.
	if in.Supersedes != "" {
		old, ok := byID[in.Supersedes]
		if !ok {
			return upsertPlan{}, fmt.Errorf("%w: supersedes entry %q is not active in %q", ErrTargetNotFound, in.Supersedes, cfg.Slug)
		}
		matchedEntry = &old
		matchedTier = "explicit"
	}
	// Tier 1b: ExtID exact match.
	if matchedEntry == nil && in.ExtID != "" {
		for i := range active {
			if active[i].ExtID != "" && active[i].ExtID == in.ExtID {
				cp := active[i]
				matchedEntry = &cp
				matchedTier = "ext_id"
				break
			}
		}
	}
	// Tier 1c: exact key match.
	if matchedEntry == nil && in.Key != "" {
		for i := range active {
			if EffectiveKey(active[i]) == in.Key {
				cp := active[i]
				matchedEntry = &cp
				matchedTier = "key"
				break
			}
		}
	}
	// Tier 1d: exact normalized text match (norm.Q).
	if matchedEntry == nil && candNorm != "" {
		for i := range active {
			if slices.Contains(in.ReplaceIDs, active[i].ID) {
				continue
			}
			if norm.Q(EffectiveText(active[i])) == candNorm {
				cp := active[i]
				matchedEntry = &cp
				matchedTier = "exact_norm"
				break
			}
		}
	}

	// Tier 2: Bigram / Jaccard similarity (excluding explicitly listed replace_ids).
	type scoredEntry struct {
		entry hubapi.LedgerEntry
		sim   float64
	}
	var llmPool []scoredEntry
	if matchedEntry == nil && len(active) > 0 {
		candBG := norm.NewBigramSet(candidateEffective)
		var high []scoredEntry
		for _, e := range active {
			if slices.Contains(in.ReplaceIDs, e.ID) {
				continue
			}
			sim := norm.JaccardSets(candBG, norm.NewBigramSet(EffectiveText(e)))
			if sim >= JaccardAutoSupersede {
				high = append(high, scoredEntry{entry: e, sim: sim})
			} else if sim >= JaccardLLMCandidate || EffectiveGroup(e) == in.Group {
				llmPool = append(llmPool, scoredEntry{entry: e, sim: sim})
			}
		}
		sort.SliceStable(high, func(i, j int) bool {
			if high[i].sim != high[j].sim {
				return high[i].sim > high[j].sim
			}
			return high[i].entry.ID < high[j].entry.ID
		})
		if len(high) == 1 {
			cp := high[0].entry
			matchedEntry = &cp
			matchedTier = "jaccard"
		} else if len(high) > 1 && len(in.ReplaceIDs) == 0 {
			conflicts := make([]ConflictCandidate, 0, len(high))
			for _, h := range high {
				conflicts = append(conflicts, ConflictCandidate{
					EntryID:    h.entry.ID,
					Key:        EffectiveKey(h.entry),
					Group:      EffectiveGroup(h.entry),
					Text:       EffectiveText(h.entry),
					Similarity: h.sim,
					Reason:     fmt.Sprintf("high bigram similarity (jaccard=%.2f)", h.sim),
				})
			}
			_, bRep := EvaluateBudget(cfg, active, in.Group, budget, now)
			cerr := &ConflictDetectedError{Conflicts: conflicts}
			return upsertPlan{
				budget: budget,
				err:    cerr,
				result: UpsertResult{
					Action:      ActionConflict,
					Rulebook:    cfg.Slug,
					MatchedTier: "jaccard",
					Conflicts:   conflicts,
					Budget:      bRep,
					Message:     cerr.Error(),
				},
			}, nil
		}
	}

	// Tier 3: Optional lightweight small-model semantic adjudication with safe rule-layer fallback.
	if matchedEntry == nil && len(in.ReplaceIDs) == 0 && len(llmPool) > 0 {
		sort.SliceStable(llmPool, func(i, j int) bool {
			if llmPool[i].sim != llmPool[j].sim {
				return llmPool[i].sim > llmPool[j].sim
			}
			pi, pj := EffectivePriority(llmPool[i].entry), EffectivePriority(llmPool[j].entry)
			if pi != pj {
				return pi > pj
			}
			return llmPool[i].entry.ID < llmPool[j].entry.ID
		})
		if len(llmPool) > MaxLLMCandidates {
			llmPool = llmPool[:MaxLLMCandidates]
		}
		if !in.SkipLLM {
			if s.Model == nil {
				llmDegraded = true
				llmDegradeReason = "model_unavailable"
			} else {
				poolEntries := make([]hubapi.LedgerEntry, len(llmPool))
				simByID := make(map[string]float64, len(llmPool))
				for i, p := range llmPool {
					poolEntries[i] = p.entry
					simByID[p.entry.ID] = p.sim
				}
				verdict, verr := s.adjudicateLLM(ctx, in.Group, candidateEffective, poolEntries)
				if verr != nil {
					llmDegraded = true
					llmDegradeReason = verr.Error()
					if s.Logf != nil {
						s.Logf("rulebook tier-3 llm degraded to deterministic layer: %v", verr)
					}
				} else {
					llmUsed = true
					switch verdict.Relation {
					case "duplicate":
						if len(verdict.TargetIDs) == 1 {
							if old, ok := byID[verdict.TargetIDs[0]]; ok {
								return noopResult(old, "llm", true), nil
							}
						}
					case "supersedes":
						if len(verdict.TargetIDs) == 1 {
							if old, ok := byID[verdict.TargetIDs[0]]; ok {
								matchedEntry = &old
								matchedTier = "llm"
							}
						} else if len(verdict.TargetIDs) > 1 {
							verdict.Relation = "ambiguous_conflict"
						}
					}
					if verdict.Relation == "ambiguous_conflict" && len(verdict.TargetIDs) > 0 {
						conflicts := make([]ConflictCandidate, 0, len(verdict.TargetIDs))
						for _, tid := range verdict.TargetIDs {
							if old, ok := byID[tid]; ok {
								conflicts = append(conflicts, ConflictCandidate{
									EntryID:    old.ID,
									Key:        EffectiveKey(old),
									Group:      EffectiveGroup(old),
									Text:       EffectiveText(old),
									Similarity: simByID[old.ID],
									Reason:     verdict.Reason,
								})
							}
						}
						if len(conflicts) > 0 {
							_, bRep := EvaluateBudget(cfg, active, in.Group, budget, now)
							cerr := &ConflictDetectedError{Conflicts: conflicts}
							return upsertPlan{
								budget: budget,
								err:    cerr,
								result: UpsertResult{
									Action:      ActionConflict,
									Rulebook:    cfg.Slug,
									MatchedTier: "llm",
									LLMUsed:     true,
									Conflicts:   conflicts,
									Budget:      bRep,
									Message:     cerr.Error(),
								},
							}, nil
						}
					}
				}
			}
		}
	}

	// Resolve supersede linkage & multi-rule consolidation.
	supersedes := ""
	key := in.Key
	extraReplace := slices.Clone(in.ReplaceIDs)
	if matchedEntry != nil {
		supersedes = matchedEntry.ID
		if key == "" && matchedEntry.Rule != nil && ValidKey(matchedEntry.Rule.Key) {
			key = matchedEntry.Rule.Key
		}
		extraReplace = removeID(extraReplace, supersedes)
	} else if len(extraReplace) > 0 {
		supersedes = extraReplace[0]
		extraReplace = extraReplace[1:]
		if key == "" {
			if old, ok := byID[supersedes]; ok && old.Rule != nil && ValidKey(old.Rule.Key) {
				key = old.Rule.Key
			}
		}
		if matchedTier == "" {
			matchedTier = "explicit"
		}
	} else {
		matchedTier = "new"
	}

	candidate := buildCandidate(key, supersedes)
	// Noop check when matched an existing entry and nothing changed (and no extra replacements).
	if matchedEntry != nil && len(extraReplace) == 0 {
		if sameRulePayload(*matchedEntry, candidate) ||
			(matchedTier == "exact_norm" && sameRuleForExactNorm(*matchedEntry, candidate, in.ExplicitPriority)) {
			return noopResult(*matchedEntry, matchedTier, llmUsed), nil
		}
	}

	// Step 4: Hard line/byte budget pre-check (both target section and total), never silently truncating.
	simActive := simulateActiveSet(active, supersedes, extraReplace, candidate)
	_, budgetRep := EvaluateBudget(cfg, simActive, in.Group, budget, now)
	if !budgetRep.WithinBudget {
		berr := &BudgetExceededError{Report: budgetRep}
		return upsertPlan{
			budget: budget,
			err:    berr,
			result: UpsertResult{
				Action:           ActionBudgetExceeded,
				Rulebook:         cfg.Slug,
				Supersedes:       supersedes,
				ReplacedIDs:      extraReplace,
				MatchedTier:      matchedTier,
				LLMUsed:          llmUsed,
				LLMDegraded:      llmDegraded,
				LLMDegradeReason: llmDegradeReason,
				Budget:           budgetRep,
				Message:          berr.Error(),
			},
		}, nil
	}

	wouldAction := ActionCreated
	if len(extraReplace) > 0 {
		wouldAction = ActionConsolidated
	} else if supersedes != "" {
		wouldAction = ActionSuperseded
	}
	ev := BuildEntryViews([]hubapi.LedgerEntry{candidate}, now)[0]
	return upsertPlan{
		candidate:      candidate,
		extraReplace:   extraReplace,
		expectedHeadID: supersedes,
		wouldAction:    wouldAction,
		budget:         budget,
		result: UpsertResult{
			Action:           wouldAction,
			Rulebook:         cfg.Slug,
			Entry:            &ev,
			Supersedes:       supersedes,
			ReplacedIDs:      extraReplace,
			MatchedTier:      matchedTier,
			LLMUsed:          llmUsed,
			LLMDegraded:      llmDegraded,
			LLMDegradeReason: llmDegradeReason,
			Budget:           budgetRep,
		},
	}, nil
}

// Retire archives ("superseded") or withdraws ("wrong") one or more active rules in a managed rulebook.
func (s *Service) Retire(ctx context.Context, req RetireRequest) (RetireResult, error) {
	slug := strings.TrimSpace(req.Rulebook)
	if !ValidSlug(slug) {
		return RetireResult{}, fmt.Errorf("%w: invalid rulebook slug %q", ErrInvalidInput, req.Rulebook)
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" || len([]rune(reason)) > 300 {
		return RetireResult{}, fmt.Errorf("%w: reason must be 1 to 300 characters", ErrInvalidInput)
	}
	if verify.Secret(reason) {
		return RetireResult{}, ErrSecretDetected
	}
	ids := dedupTrimmed(req.IDs)
	keys := dedupTrimmed(req.Keys)
	if len(ids) == 0 && len(keys) == 0 {
		return RetireResult{}, fmt.Errorf("%w: at least one id or key is required", ErrInvalidInput)
	}
	cfg, err := s.resolveConfig(ctx, slug, nil)
	if err != nil {
		return RetireResult{}, err
	}
	all, err := s.fetchEntries(ctx, cfg.Slug, "all", false)
	if err != nil {
		return RetireResult{}, err
	}
	now := s.now()
	activeByID := map[string]hubapi.LedgerEntry{}
	activeByKey := map[string]hubapi.LedgerEntry{}
	allByID := map[string]hubapi.LedgerEntry{}
	for _, e := range all {
		allByID[e.ID] = e
		if IsActiveAt(e, now) {
			activeByID[e.ID] = e
			if k := EffectiveKey(e); k != "" {
				activeByKey[k] = e
			}
		}
	}

	var targets []hubapi.LedgerEntry
	seenTarget := map[string]bool{}
	var notFound, alreadyInactive []string

	for _, id := range ids {
		if e, ok := activeByID[id]; ok {
			if !seenTarget[e.ID] {
				seenTarget[e.ID] = true
				targets = append(targets, e)
			}
			continue
		}
		if _, ok := allByID[id]; ok {
			alreadyInactive = append(alreadyInactive, id)
		} else {
			notFound = append(notFound, id)
		}
	}
	for _, k := range keys {
		if e, ok := activeByKey[k]; ok {
			if !seenTarget[e.ID] {
				seenTarget[e.ID] = true
				targets = append(targets, e)
			}
			continue
		}
		foundInactive := false
		for _, e := range all {
			if EffectiveKey(e) == k {
				foundInactive = true
				break
			}
		}
		if foundInactive {
			alreadyInactive = append(alreadyInactive, k)
		} else {
			notFound = append(notFound, k)
		}
	}

	status := "superseded"
	if req.MarkWrong {
		status = "wrong"
	}
	if req.DryRun {
		views := BuildEntryViews(targets, now)
		return RetireResult{
			Rulebook:        cfg.Slug,
			Status:          status,
			Retired:         views,
			NotFound:        notFound,
			AlreadyInactive: alreadyInactive,
			DryRun:          true,
			Message:         fmt.Sprintf("dry_run: would mark %d rule(s) %s in %s", len(views), status, cfg.Slug),
		}, nil
	}

	var retiredEntries []hubapi.LedgerEntry
	for idx, target := range targets {
		cp := target
		idem := strings.TrimSpace(req.IdempotencyKey)
		if idem != "" {
			idem = fmt.Sprintf("%s-%d", idem, idx)
		} else {
			idem = deterministicWithdrawKey(cfg.Slug, cp.ID, status, reason)
		}
		wdReq := hubapi.LedgerWithdrawRequest{
			ID:             cp.ID,
			Status:         status,
			Reason:         reason,
			OwnerUIToken:   strings.TrimSpace(req.OwnerUIToken),
			CallerSession:  strings.TrimSpace(req.CallerSession),
			ExpectedHeadID: cp.ID,
			IdempotencyKey: idem,
			Rulebook:       cfg.Slug,
			TargetType:     cp.Type,
			TargetEntry:    &cp,
		}
		_, err := s.Client.WithdrawEntry(ctx, wdReq)
		var ce *hubapi.ConflictError
		if err != nil && errors.As(err, &ce) && ce.CurrentHeadID != "" {
			// Single automatic retry if the active head advanced for the same key.
			// Hub owner_ui_token is single-use and already consumed on attempt 1, so only retry when
			// authorized by caller_session (or without an owner_ui_token).
			s.InvalidateCache(cfg.Slug)
			if wdReq.OwnerUIToken != "" && wdReq.CallerSession == "" {
				return RetireResult{}, ce
			}
			fresh, ferr := s.fetchEntries(ctx, cfg.Slug, "active", true)
			if ferr != nil {
				return RetireResult{}, err
			}
			head, ok := findConflictHead(filterActive(fresh, s.now()), ce.CurrentHeadID, EffectiveKey(cp))
			if !ok {
				return RetireResult{}, err
			}
			wdReq.ID = head.ID
			wdReq.ExpectedHeadID = head.ID
			wdReq.TargetEntry = &head
			wdReq.IdempotencyKey = idem + "-r1"
			if _, err = s.Client.WithdrawEntry(ctx, wdReq); err != nil {
				return RetireResult{}, err
			}
			cp = head
		} else if err != nil {
			return RetireResult{}, err
		}
		retiredEntries = append(retiredEntries, cp)
	}
	if len(retiredEntries) > 0 {
		s.InvalidateCache(cfg.Slug)
	}
	views := BuildEntryViews(retiredEntries, now)
	return RetireResult{
		Rulebook:        cfg.Slug,
		Status:          status,
		Retired:         views,
		NotFound:        notFound,
		AlreadyInactive: alreadyInactive,
		Message:         fmt.Sprintf("marked %d rule(s) %s in %s (not_found=%d, already_inactive=%d)", len(views), status, cfg.Slug, len(notFound), len(alreadyInactive)),
	}, nil
}

// Import batch-imports rules from a generic ImportSpec.
// In dry-run mode it overlays simulated additions in memory so intra-batch duplicates,
// cumulative hard budgets, and rendered Markdown accurately reflect the entire batch without writing to Hub.
// Repeated apply runs are idempotent: unchanged rules are skipped as noop.
func (s *Service) Import(ctx context.Context, spec ImportSpec, opts ImportOptions) (*ImportReport, error) {
	slug := strings.TrimSpace(opts.Rulebook)
	if slug == "" {
		slug = strings.TrimSpace(spec.Rulebook)
	}
	if !ValidSlug(slug) {
		return nil, fmt.Errorf("%w: rulebook slug is required and must be valid", ErrInvalidInput)
	}
	var fallback *Config
	if spec.Config != nil {
		cp := *spec.Config
		if cp.Slug == "" {
			cp.Slug = slug
		}
		fallback = &cp
	} else if opts.DryRun {
		fallback = &Config{Slug: slug, Title: slug, MaxLines: DefaultMaxLines, MaxBytes: DefaultMaxBytes}
	}

	var cfg Config
	var err error
	if s.Client != nil {
		cfg, err = s.resolveConfig(ctx, slug, fallback)
		if err != nil {
			return nil, err
		}
	} else if opts.DryRun && fallback != nil {
		cfg = *fallback
	} else {
		return nil, ErrClientUnavailable
	}

	var existingActive []hubapi.LedgerEntry
	if s.Client != nil {
		raw, rerr := s.fetchEntries(ctx, cfg.Slug, "active", !opts.DryRun)
		if rerr != nil {
			if opts.DryRun && (errors.Is(rerr, hubapi.ErrWaitingHub) || errors.Is(rerr, ErrClientUnavailable)) {
				existingActive = nil
			} else {
				return nil, rerr
			}
		} else {
			existingActive = filterActive(raw, s.now())
		}
	}

	report := &ImportReport{
		Rulebook: cfg.Slug,
		DryRun:   opts.DryRun,
		Total:    len(spec.Items),
		Items:    make([]ImportItemResult, 0, len(spec.Items)),
	}

	virtualActive := cloneEntries(existingActive)
	for i, item := range spec.Items {
		req := UpsertRequest{
			Rulebook:        cfg.Slug,
			Key:             item.Key,
			Group:           item.Group,
			Text:            item.Text,
			CompactText:     item.CompactText,
			Priority:        item.Priority,
			Quote:           item.Quote,
			ProvenanceNote:  item.ProvenanceNote,
			ExpiresAt:       item.ExpiresAt,
			ReviewBy:        item.ReviewBy,
			UntilCondition:  item.UntilCondition,
			ExtID:           item.ExtID,
			SupersedeNote:   item.SupersedeNote,
			DryRun:          opts.DryRun,
			SkipLLM:         opts.SkipLLM,
			OwnerUIToken:    opts.OwnerUIToken,
			CallerSession:   opts.CallerSession,
			SectionMaxLines: opts.SectionMaxLines,
			SectionMaxBytes: opts.SectionMaxBytes,
		}
		var res UpsertResult
		if opts.DryRun {
			res, err = s.upsertWithConfig(ctx, req, &cfg, virtualActive, true)
		} else {
			res, err = s.upsertWithConfig(ctx, req, &cfg, nil, false)
		}
		ir := ImportItemResult{
			Index: i,
			Key:   strings.TrimSpace(item.Key),
			Group: strings.TrimSpace(item.Group),
		}
		if res.Entry != nil {
			ir.Key = res.Entry.Key
			ir.Group = res.Entry.Group
			ir.EntryID = res.Entry.ID
		}
		ir.Supersedes = res.Supersedes
		if err != nil {
			ir.Action = res.Action
			if ir.Action == "" {
				ir.Action = "error"
			}
			ir.Error = err.Error()
			report.Failed++
			report.Items = append(report.Items, ir)
			continue
		}
		switch res.Action {
		case ActionNoop:
			ir.Action = ActionNoop
			report.Skipped++
		case ActionDryRun:
			if res.Supersedes != "" {
				ir.Action = ActionSuperseded
				report.Superseded++
			} else {
				ir.Action = ActionCreated
				report.Created++
			}
			// Advance virtual active snapshot so subsequent dry-run items detect duplicates and cumulative budgets.
			simEntry := entryFromView(res.Entry, cfg)
			if simEntry.ID == "" {
				simEntry.ID = fmt.Sprintf("dry-%d", i+1)
			}
			virtualActive = simulateActiveSet(virtualActive, res.Supersedes, res.ReplacedIDs, simEntry)
		case ActionCreated:
			ir.Action = ActionCreated
			report.Created++
		case ActionSuperseded, ActionConsolidated:
			ir.Action = res.Action
			report.Superseded++
		default:
			ir.Action = res.Action
		}
		report.Items = append(report.Items, ir)
	}

	// Render final preview & budget report.
	finalEntries := virtualActive
	if !opts.DryRun && s.Client != nil {
		if fresh, ferr := s.fetchEntries(ctx, cfg.Slug, "all", true); ferr == nil {
			finalEntries = fresh
		}
	}
	budget := EffectiveBudget(cfg, mergeBudgetMap(s.SectionMaxLines, opts.SectionMaxLines), mergeBudgetMap(s.SectionMaxBytes, opts.SectionMaxBytes))
	_, bRep := EvaluateBudget(cfg, filterActive(finalEntries, s.now()), "", budget, s.now())
	cfgForRender := cfg
	cfgForRender.MaxLines = budget.MaxLines
	cfgForRender.MaxBytes = budget.MaxBytes
	rendered := RenderActive(cfgForRender, finalEntries, RenderOptions{
		Revision:       len(finalEntries),
		Now:            s.now(),
		IncludeHistory: true,
	})
	rendered.WithinBudget = bRep.WithinBudget
	report.Budget = bRep
	report.Render = rendered
	return report, nil
}

// --- Tier 3 lightweight model semantic adjudication ---

type llmDedupVerdict struct {
	Relation  string   `json:"relation"`
	TargetIDs []string `json:"target_ids"`
	Reason    string   `json:"reason"`
}

var llmDedupSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["relation", "target_ids", "reason"],
  "properties": {
    "relation": {"type": "string", "enum": ["duplicate", "supersedes", "ambiguous_conflict", "complementary"]},
    "target_ids": {"type": "array", "items": {"type": "string"}},
    "reason": {"type": "string"}
  }
}`)

const llmDedupSystem = "You compare an incoming operational rule against existing active rules in the same rulebook. " +
	"Answer strict JSON matching the schema. Use 'duplicate' if the incoming rule states the same policy as one existing rule, " +
	"'supersedes' if it updates or reverses one existing rule on the same topic, 'ambiguous_conflict' if it overlaps or conflicts with multiple existing rules, " +
	"and 'complementary' if it is an independent new rule. Only cite target_ids that appear verbatim in candidates."

func (s *Service) adjudicateLLM(ctx context.Context, group, text string, candidates []hubapi.LedgerEntry) (llmDedupVerdict, error) {
	type candWire struct {
		ID    string `json:"id"`
		Key   string `json:"key"`
		Group string `json:"group"`
		Text  string `json:"text"`
	}
	payload := struct {
		Incoming struct {
			Group string `json:"group"`
			Text  string `json:"text"`
		} `json:"incoming"`
		Candidates []candWire `json:"candidates"`
	}{}
	payload.Incoming.Group = group
	payload.Incoming.Text = text

	validIDs := map[string]bool{}
	for _, c := range candidates {
		item := candWire{
			ID:    c.ID,
			Key:   EffectiveKey(c),
			Group: EffectiveGroup(c),
			Text:  EffectiveText(c),
		}
		payload.Candidates = append(payload.Candidates, item)
		raw, _ := json.Marshal(payload)
		if len(raw) > MaxLLMInputBytes {
			payload.Candidates = payload.Candidates[:len(payload.Candidates)-1]
			break
		}
		validIDs[c.ID] = true
	}
	if len(payload.Candidates) == 0 {
		return llmDedupVerdict{Relation: "complementary"}, nil
	}
	userJSON, err := json.Marshal(payload)
	if err != nil {
		return llmDedupVerdict{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, DefaultLLMTimeoutSec*time.Second)
	defer cancel()
	resp, err := s.Model.Complete(cctx, model.Request{
		Step:      "rulebook_dedup",
		Tier:      model.Small,
		System:    llmDedupSystem,
		User:      string(userJSON),
		MaxTokens: 320,
		Schema:    llmDedupSchema,
		Timeout:   DefaultLLMTimeoutSec,
	})
	if err != nil {
		return llmDedupVerdict{}, err
	}
	var out llmDedupVerdict
	if err := json.Unmarshal([]byte(strings.TrimSpace(resp.Text)), &out); err != nil {
		return llmDedupVerdict{}, fmt.Errorf("invalid model verdict JSON: %w", err)
	}
	out.Relation = strings.TrimSpace(out.Relation)
	switch out.Relation {
	case "duplicate", "supersedes", "ambiguous_conflict", "complementary":
	default:
		return llmDedupVerdict{}, fmt.Errorf("unknown verdict relation %q", out.Relation)
	}
	var cleanIDs []string
	for _, id := range out.TargetIDs {
		id = strings.TrimSpace(id)
		if validIDs[id] && !slices.Contains(cleanIDs, id) {
			cleanIDs = append(cleanIDs, id)
		}
	}
	if (out.Relation == "duplicate" || out.Relation == "supersedes" || out.Relation == "ambiguous_conflict") && len(cleanIDs) == 0 {
		return llmDedupVerdict{}, errors.New("model verdict cited no valid candidate id")
	}
	out.TargetIDs = cleanIDs
	return out, nil
}

// --- Helpers ---

func filterActive(entries []hubapi.LedgerEntry, now time.Time) []hubapi.LedgerEntry {
	out := make([]hubapi.LedgerEntry, 0, len(entries))
	for _, e := range entries {
		if IsActiveAt(e, now) {
			out = append(out, e)
		}
	}
	return out
}

func normalizeGroup(cfg Config, raw string) (string, error) {
	g := strings.TrimSpace(raw)
	if g == "" {
		if len(cfg.Groups) > 0 {
			return strings.TrimSpace(cfg.Groups[0]), nil
		}
		return DefaultGroup, nil
	}
	if len(cfg.Groups) == 0 || strings.EqualFold(g, DefaultGroup) {
		if strings.EqualFold(g, DefaultGroup) && !slices.Contains(cfg.Groups, g) {
			return DefaultGroup, nil
		}
		return g, nil
	}
	for _, allowed := range cfg.Groups {
		if strings.EqualFold(strings.TrimSpace(allowed), g) {
			return strings.TrimSpace(allowed), nil
		}
	}
	return "", fmt.Errorf("%w: group %q must be one of %v or %q", ErrInvalidInput, g, cfg.Groups, DefaultGroup)
}

func groupRank(groups []string, g string) int {
	for i, name := range groups {
		if name == g {
			return i
		}
	}
	return len(groups)
}

func sameRulePayload(a, b hubapi.LedgerEntry) bool {
	if norm.Q(a.Text) != norm.Q(b.Text) {
		return false
	}
	if EffectiveGroup(a) != EffectiveGroup(b) {
		return false
	}
	if EffectivePriority(a) != EffectivePriority(b) {
		return false
	}
	var ac, bc, ar, br, au, bu, ap, bp string
	if a.Rule != nil {
		ac, ar, au, ap = strings.TrimSpace(a.Rule.CompactText), strings.TrimSpace(a.Rule.ReviewBy),
			strings.TrimSpace(a.Rule.UntilCondition), strings.TrimSpace(a.Rule.ProvenanceNote)
	}
	if b.Rule != nil {
		bc, br, bu, bp = strings.TrimSpace(b.Rule.CompactText), strings.TrimSpace(b.Rule.ReviewBy),
			strings.TrimSpace(b.Rule.UntilCondition), strings.TrimSpace(b.Rule.ProvenanceNote)
	}
	if norm.Q(ac) != norm.Q(bc) || ar != br || au != bu || ap != bp {
		return false
	}
	if !sameOptionalTime(a.ExpiresAt, b.ExpiresAt) {
		return false
	}
	return true
}

// sameRuleForExactNorm checks whether an implicit exact-text duplicate introduces any new or conflicting
// metadata; omitting optional fields on a restated rule should not erase existing provenance or downgrade priority.
func sameRuleForExactNorm(existing, incoming hubapi.LedgerEntry, explicitPriority bool) bool {
	if norm.Q(EffectiveText(existing)) != norm.Q(EffectiveText(incoming)) {
		return false
	}
	if EffectiveGroup(existing) != EffectiveGroup(incoming) {
		return false
	}
	if explicitPriority && EffectivePriority(existing) != EffectivePriority(incoming) {
		return false
	}
	if incoming.Rule != nil {
		var er hubapi.LedgerRule
		if existing.Rule != nil {
			er = *existing.Rule
		}
		if p := strings.TrimSpace(incoming.Rule.ProvenanceNote); p != "" && p != strings.TrimSpace(er.ProvenanceNote) {
			return false
		}
		if r := strings.TrimSpace(incoming.Rule.ReviewBy); r != "" && r != strings.TrimSpace(er.ReviewBy) {
			return false
		}
		if u := strings.TrimSpace(incoming.Rule.UntilCondition); u != "" && u != strings.TrimSpace(er.UntilCondition) {
			return false
		}
	}
	if incoming.ExpiresAt != nil && !incoming.ExpiresAt.IsZero() && !sameOptionalTime(existing.ExpiresAt, incoming.ExpiresAt) {
		return false
	}
	return true
}

func sameOptionalTime(a, b *time.Time) bool {
	az := a == nil || a.IsZero()
	bz := b == nil || b.IsZero()
	if az && bz {
		return true
	}
	if az != bz {
		return false
	}
	return a.UTC().Equal(b.UTC())
}

func simulateActiveSet(active []hubapi.LedgerEntry, supersedes string, extraReplace []string, candidate hubapi.LedgerEntry) []hubapi.LedgerEntry {
	drop := map[string]bool{}
	if supersedes != "" {
		drop[supersedes] = true
	}
	for _, id := range extraReplace {
		drop[id] = true
	}
	out := make([]hubapi.LedgerEntry, 0, len(active)+1)
	for _, e := range active {
		if drop[e.ID] {
			continue
		}
		out = append(out, e)
	}
	out = append(out, candidate)
	return out
}

func findConflictHead(active []hubapi.LedgerEntry, currentHeadID, key string) (hubapi.LedgerEntry, bool) {
	if currentHeadID != "" {
		for _, e := range active {
			if e.ID == currentHeadID {
				return e, true
			}
		}
	}
	if key != "" {
		for _, e := range active {
			if EffectiveKey(e) == key {
				return e, true
			}
		}
	}
	return hubapi.LedgerEntry{}, false
}

func deriveRuleKey(group, text string) string {
	g := sanitizeKeySegment(group, 24)
	if g == "" {
		g = DefaultGroup
	}
	words := extractASCIIWords(text, 4)
	suffix := strings.Join(words, "-")
	if len(suffix) < 3 {
		sum := sha256.Sum256([]byte(group + "\x00" + norm.Q(text)))
		suffix = "r-" + hex.EncodeToString(sum[:4])
	}
	key := g + "." + suffix
	if len(key) > 80 {
		key = strings.TrimRight(key[:80], ".-_")
	}
	if !ValidKey(key) {
		sum := sha256.Sum256([]byte(group + "\x00" + text))
		return "rule." + hex.EncodeToString(sum[:6])
	}
	return key
}

func sanitizeKeySegment(s string, maxLen int) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || r == '.' || unicode.IsSpace(r):
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.Trim(b.String(), "-_.")
}

func extractASCIIWords(s string, maxWords int) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 && len(words) < maxWords {
			w := cur.String()
			if len(w) > 12 {
				w = w[:12]
			}
			words = append(words, w)
		}
		cur.Reset()
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

func dedupTrimmed(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func removeID(in []string, target string) []string {
	if len(in) == 0 || target == "" {
		return in
	}
	out := make([]string, 0, len(in))
	for _, id := range in {
		if id != target {
			out = append(out, id)
		}
	}
	return out
}

func mergeBudgetMap(base, override map[string]int) map[string]int {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]int, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func deterministicIdempotencyKey(slug string, e hubapi.LedgerEntry, replaceIDs []string) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	write(slug)
	write(e.Text)
	write(e.Supersedes)
	write(strings.Join(replaceIDs, ","))
	if e.Rule != nil {
		write(e.Rule.Key)
		write(e.Rule.Group)
		write(e.Rule.CompactText)
		write(fmt.Sprintf("%d", e.Rule.Priority))
		write(e.Rule.ReviewBy)
		write(e.Rule.UntilCondition)
		write(e.Rule.ProvenanceNote)
	}
	if e.ExpiresAt != nil && !e.ExpiresAt.IsZero() {
		write(e.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return "rb-" + hex.EncodeToString(h.Sum(nil)[:12])
}

func deterministicWithdrawKey(slug, id, status, reason string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", slug, id, status, reason)
	return "rbw-" + hex.EncodeToString(h.Sum(nil)[:12])
}

func entryFromView(v *EntryView, cfg Config) hubapi.LedgerEntry {
	if v == nil {
		return hubapi.LedgerEntry{}
	}
	return hubapi.LedgerEntry{
		ID:         v.ID,
		Type:       "rule",
		Text:       v.Text,
		Quote:      v.Quote,
		RelayedVia: []string{},
		At:         v.At,
		ExpiresAt:  v.ExpiresAt,
		Supersedes: v.Supersedes,
		Trust:      v.Trust,
		Status:     "active",
		By:         v.By,
		Tags:       []string{hubapi.RulebookTagPrefix + cfg.Slug},
		Scope:      cfg.Scope,
		ExtID:      v.ExtID,
		Rule: &hubapi.LedgerRule{
			Rulebook:       cfg.Slug,
			Key:            v.Key,
			Group:          v.Group,
			Priority:       v.Priority,
			CompactText:    v.CompactText,
			ReviewBy:       v.ReviewBy,
			UntilCondition: v.UntilCondition,
			SupersedeNote:  v.SupersedeNote,
			ProvenanceNote: v.ProvenanceNote,
		},
	}
}
