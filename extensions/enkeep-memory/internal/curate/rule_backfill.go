package curate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// RuleBackfillSchemaVersion binds cache keys and output validation to this metadata contract.
const RuleBackfillSchemaVersion = 2

const (
	defaultRuleBackfillBatchSize = 25
	defaultRuleBackfillEffort    = "minimal"
	ruleBackfillPromptVersion    = "rule-backfill-meta/v2"
	ruleBackfillCacheVersion     = 2
	ruleBackfillSituationMax     = 160
	ruleBackfillCompactMax       = 120
	ruleBackfillTextMax          = 800
	ruleBackfillCompactMinRunes  = 8
	ruleBackfillScenarioFlag     = entry.FlagScenarioPrefix
	ruleBackfillBackupSuffix     = ".bak-rule-meta-"
)

// RuleBackfillOptions configures the one-off offline metadata backfill.
type RuleBackfillOptions struct {
	StateDir  string
	Model     model.Model // nil uses cache/deterministic metadata only
	Effort    string      // defaults to "minimal"; forwarded in model.Request
	BatchSize int         // defaults to 25
	Limit     int         // max pending objects after cache filtering; 0 means all
	Lang      string      // defaults to zh-Hans
	DryRun    bool        // load and call the model, but write no state, ledger, backup, or cache file
	CachePath string      // defaults to <state>/backfill-rule-meta-cache.json
	Now       func() time.Time
	Logf      func(format string, args ...any)
}

// RuleBackfillReport contains counts only. It never includes rule text, entry text,
// situations, quotes, IDs, cache values, or any other user-derived content.
type RuleBackfillReport struct {
	SchemaVersion      int     `json:"schema_version"`
	Mode               string  `json:"mode"`
	RulesSeen          int     `json:"rules_seen"`
	RulesEligible      int     `json:"rules_eligible"`
	EntriesSeen        int     `json:"entries_seen"`
	EntriesEligible    int     `json:"entries_eligible"`
	SkippedUserEdited  int     `json:"skipped_user_edited"`
	Selected           int     `json:"selected"`
	UpdatedRules       int     `json:"updated_rules"`
	UpdatedEntries     int     `json:"updated_entries"`
	SituationsFilled   int     `json:"situations_filled"`
	ScenarioTagsFilled int     `json:"scenario_tags_filled"`
	CompactsFilled     int     `json:"compacts_filled"`
	Batches            int     `json:"batches"`
	ModelCalls         int     `json:"model_calls"`
	CacheHits          int     `json:"cache_hits"`
	CacheMisses        int     `json:"cache_misses"`
	CacheHitRate       float64 `json:"cache_hit_rate"`
	CacheWriteErrors   int     `json:"cache_write_errors"`
	UnreadableBatches  int     `json:"unreadable_batches"`
	RefusedBatches     int     `json:"refused_batches"`
	FailedBatches      int     `json:"failed_batches"`
	FailedObjects      int     `json:"failed_objects"`
	MissingResults     int     `json:"missing_results"`
	StateBackups       int     `json:"state_backups"`
	ElapsedMS          int64   `json:"elapsed_ms"`
}

type ruleBackfillCache struct {
	Version       int                           `json:"version"`
	PromptVersion string                        `json:"prompt_version"`
	Items         map[string]ruleBackfillCached `json:"items"`
}

type ruleBackfillCached struct {
	Done         bool     `json:"done"`
	Situation    string   `json:"situation,omitempty"`
	ScenarioTags []string `json:"scenario_tags,omitempty"`
	CompactText  string   `json:"compact_text,omitempty"`
}

type ruleBackfillObject struct {
	ObjectID       string   `json:"object_id"`
	Kind           string   `json:"kind"`
	Facet          string   `json:"facet,omitempty"`
	Type           string   `json:"type,omitempty"`
	Scope          string   `json:"scope,omitempty"`
	Text           string   `json:"text"`
	Situation      string   `json:"situation,omitempty"`
	CompactText    string   `json:"compact_text,omitempty"`
	Exception      string   `json:"exception,omitempty"`
	Choice         string   `json:"choice,omitempty"`
	Rejected       string   `json:"rejected,omitempty"`
	ScenarioTags   []string `json:"scenario_tags,omitempty"`
	ViolationCount int      `json:"violation_count,omitempty"`
	UserEdited     bool     `json:"user_edited,omitempty"`
	NeedCompact    bool     `json:"need_compact,omitempty"`
}

type ruleBackfillTarget struct {
	kind          string
	id            string
	hash          string
	rule          *ledger.LedgerRule
	entry         *entry.Entry
	userEdited    bool
	needSituation bool
	needTags      bool
	needCompact   bool
	object        ruleBackfillObject
	cached        *ruleBackfillCached
}

type ruleBackfillAnswer struct {
	Items []ruleBackfillAnswerItem `json:"items"`
}

type ruleBackfillAnswerItem struct {
	ObjectID     string   `json:"object_id"`
	Situation    string   `json:"situation,omitempty"`
	ScenarioTags []string `json:"scenario_tags,omitempty"`
	CompactText  string   `json:"compact_text,omitempty"`
}

const ruleBackfillPrompt = `You enrich existing collaboration-rule metadata. Return only JSON matching the schema.

Input JSON:
- language: write situation and compact_text in this language, with no foreign-script bleed.
- scenario_codes: the only allowed scenario tags.
- objects: up to 25 rules or stable workflow/judgement entries. Each object has an opaque object_id and the current fields.

For every object, return one item with the same object_id. All output fields except object_id are optional:
- situation: one specific sentence naming the concrete collaboration fork where the rule applies. Avoid vague filler such as "at work", "as needed", or "when appropriate".
- scenario_tags: one or two codes from scenario_codes. Never invent codes and never return more than two.
- compact_text: only when need_compact is true. State a concrete, verifiable action or prohibition boundary in 35-65 Chinese characters or 15-28 English words. Preserve every explicit exception and condition. Do not add a mechanical imperative prefix, slogan, count, or fabricated fact.

Do not replace existing text. When user_edited is true, leave situation and compact_text empty and return scenario_tags only if the input has none. When need_compact is false, leave compact_text empty. Return no quotes and no dialogue.`

var ruleBackfillSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["items"],
  "properties": {
    "items": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["object_id"],
        "properties": {
          "object_id": { "type": "string" },
          "situation": { "type": "string" },
          "scenario_tags": {
            "type": "array",
            "maxItems": 2,
            "items": {
              "type": "string",
              "enum": ["dispatch", "report", "ask_user", "task_start", "verify_gate", "code_review", "schedule", "config_ops", "credentials", "external_comm", "debug_rootcause", "doc_format", "decision_tradeoff", "project_local"]
            }
          },
          "compact_text": { "type": "string" }
        }
      }
    }
  }
}`)

// RunRuleBackfill performs the offline metadata backfill. It is intentionally conservative:
// user-edited wording is never replaced, parse/transport failures skip only their batch, and all
// persisted writes are atomic. In DryRun mode it never creates the cache, backup, state, or ledger.
func RunRuleBackfill(ctx context.Context, opts RuleBackfillOptions) (RuleBackfillReport, error) {
	started := time.Now()
	if opts.Now != nil {
		started = opts.Now()
	}
	rep := RuleBackfillReport{SchemaVersion: RuleBackfillSchemaVersion, Mode: "apply"}
	if opts.DryRun {
		rep.Mode = "dry-run"
	}
	if strings.TrimSpace(opts.StateDir) == "" {
		return rep, errors.New("state directory is required")
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = defaultRuleBackfillBatchSize
	}
	if opts.Effort == "" {
		opts.Effort = defaultRuleBackfillEffort
	}
	lang := strings.TrimSpace(opts.Lang)
	if lang == "" {
		lang = "zh-Hans"
	}
	cachePath := strings.TrimSpace(opts.CachePath)
	if cachePath == "" {
		cachePath = filepath.Join(opts.StateDir, "backfill-rule-meta-cache.json")
	}

	var (
		stStore *store.Store
		st      *store.State
	)
	if opts.DryRun {
		loaded, err := store.Load(filepath.Join(opts.StateDir, "state.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return rep, fmt.Errorf("load state: %w", err)
		}
		if loaded != nil {
			st = loaded
		} else {
			st = &store.State{Entries: map[string]*entry.Entry{}}
		}
	} else {
		var err error
		stStore, err = store.Open(opts.StateDir)
		if err != nil {
			return rep, fmt.Errorf("open state: %w", err)
		}
		defer stStore.Close()
		stStore.Lock()
		// Backfill scans and mutates only the hot entries in st.S. Do not acquire or load the cold
		// tier: loading it and saving the full state would inline cold entries and risk OOM. The
		// deferred unlock runs before Close because it is registered after Close.
		defer stStore.Unlock()
		st = stStore.S
	}
	if st.Entries == nil {
		st.Entries = map[string]*entry.Entry{}
	}

	ls, err := ledger.LoadState(opts.StateDir)
	if err != nil {
		return rep, fmt.Errorf("load ledger: %w", err)
	}

	cache := loadRuleBackfillCache(cachePath)
	targets := collectRuleBackfillTargets(st, ls, &rep, lang)
	pending := selectRuleBackfillPending(targets, cache, &rep)
	if opts.Limit > 0 && len(pending) > opts.Limit {
		pending = pending[:opts.Limit]
	}
	rep.Selected = len(pending)

	stateBackedUp := false
	ledgerBackedUp := false
	stamp := started.UTC().Format("20060102T150405.000000000Z")
	newCacheEntries := 0
	multipleBatches := (len(pending)+opts.BatchSize-1)/opts.BatchSize >= 2

	for start := 0; start < len(pending); start += opts.BatchSize {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		end := min(start+opts.BatchSize, len(pending))
		batch := pending[start:end]
		rep.Batches++

		missing := make([]*ruleBackfillTarget, 0, len(batch))
		for _, t := range batch {
			if t.cached != nil {
				continue
			}
			missing = append(missing, t)
		}

		if len(missing) > 0 && opts.Model != nil {
			answer, err := callRuleBackfillBatch(ctx, opts.Model, opts.Effort, lang, missing, multipleBatches)
			rep.ModelCalls++
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return rep, ctxErr
				}
				rep.FailedObjects += len(missing)
				switch {
				case errors.Is(err, errRuleBackfillUnreadable):
					rep.UnreadableBatches++
				case isRuleBackfillRefusal(err):
					rep.RefusedBatches++
				default:
					rep.FailedBatches++
				}
				logRuleBackfillf(opts.Logf, "rule backfill: batch skipped after model error (%d objects)", len(missing))
				continue
			}
			seen := map[string]bool{}
			for _, item := range answer.Items {
				idx := ruleBackfillObjectIndex(missing, item.ObjectID)
				if idx < 0 || seen[item.ObjectID] {
					continue
				}
				seen[item.ObjectID] = true
				meta := normalizeRuleBackfillCached(item, lang)
				cache.Items[missing[idx].hash] = meta
				newCacheEntries++
				missing[idx].cached = &meta
			}
			for _, t := range missing {
				if t.cached == nil {
					rep.MissingResults++
				}
			}
		} else if len(missing) > 0 {
			// No model: leave uncached objects untouched rather than inventing metadata.
		}

		ledgerChanged := false
		entriesChanged := false
		for _, t := range batch {
			if t.cached == nil {
				continue
			}
			changed, situations, tags, compacts := applyRuleBackfillResult(t, *t.cached, lang)
			if !changed {
				continue
			}
			rep.SituationsFilled += situations
			rep.ScenarioTagsFilled += tags
			rep.CompactsFilled += compacts
			if t.kind == "rule" {
				rep.UpdatedRules++
				ledgerChanged = true
			} else {
				rep.UpdatedEntries++
				entriesChanged = true
			}
		}

		if opts.DryRun {
			continue
		}
		if newCacheEntries > 0 {
			if err := saveRuleBackfillCache(cachePath, cache); err != nil {
				rep.CacheWriteErrors++
				logRuleBackfillf(opts.Logf, "rule backfill: cache write failed; continuing without checkpoint")
			}
			newCacheEntries = 0
		}
		if entriesChanged && !stateBackedUp {
			ok, berr := backupRuleBackfillFile(filepath.Join(opts.StateDir, "state.json"), stamp)
			if berr != nil {
				return rep, fmt.Errorf("back up state: %w", berr)
			}
			if ok {
				rep.StateBackups++
			}
			stateBackedUp = true
		}
		if ledgerChanged && !ledgerBackedUp {
			ok, berr := backupRuleBackfillFile(filepath.Join(opts.StateDir, ledger.File), stamp)
			if berr != nil {
				return rep, fmt.Errorf("back up ledger: %w", berr)
			}
			if ok {
				rep.StateBackups++
			}
			ledgerBackedUp = true
		}
		if entriesChanged {
			saved, serr := stStore.SaveHotStateOnly()
			if serr != nil {
				return rep, fmt.Errorf("save hot state: %w", serr)
			}
			if !saved {
				return rep, errors.New("save hot state refused while the cold tier is loaded")
			}
		}
		if ledgerChanged {
			ls.UpdatedAt = started.UTC().Format("2006-01-02")
			if err := ledger.SaveState(opts.StateDir, ls); err != nil {
				return rep, fmt.Errorf("save ledger: %w", err)
			}
		}
	}

	if rep.CacheHits+rep.CacheMisses > 0 {
		rep.CacheHitRate = float64(rep.CacheHits) / float64(rep.CacheHits+rep.CacheMisses)
	}
	rep.ElapsedMS = time.Since(started).Milliseconds()
	if opts.Now != nil {
		rep.ElapsedMS = opts.Now().Sub(started).Milliseconds()
	}

	return rep, nil
}

func logRuleBackfillf(logf func(format string, args ...any), format string, args ...any) {
	if logf != nil {
		logf(format, args...)
	}
}

func isRuleBackfillRefusal(err error) bool {
	cause, ok := model.SplitCauseOf(err)
	return ok && cause == model.SplitCauseRefused
}

var errRuleBackfillUnreadable = errors.New("rule backfill: unreadable answer")

func callRuleBackfillBatch(ctx context.Context, m model.Model, effort, lang string, batch []*ruleBackfillTarget, multiple bool) (ruleBackfillAnswer, error) {
	objects := make([]ruleBackfillObject, 0, len(batch))
	for i, t := range batch {
		obj := t.object
		obj.ObjectID = fmt.Sprintf("o%d", i+1)
		objects = append(objects, obj)
	}
	body, err := json.Marshal(map[string]any{
		"language":       lang,
		"scenario_codes": entry.Scenarios,
		"objects":        objects,
	})
	if err != nil {
		return ruleBackfillAnswer{}, err
	}
	resp, err := m.Complete(ctx, model.Request{
		Step:      "rule_backfill_meta",
		Tier:      model.Small,
		System:    ruleBackfillPrompt,
		User:      string(body),
		MaxTokens: 12000,
		Schema:    ruleBackfillSchema,
		Effort:    effort, CacheSystem: model.BatchCache("rule_backfill_meta", multiple),
	})
	if err != nil {
		return ruleBackfillAnswer{}, err
	}
	raw := extractRuleBackfillJSON(resp.Text)
	var out ruleBackfillAnswer
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return ruleBackfillAnswer{}, fmt.Errorf("%w: %v", errRuleBackfillUnreadable, err)
	}
	if len(out.Items) == 0 && len(batch) > 0 {
		return ruleBackfillAnswer{}, errRuleBackfillUnreadable
	}
	return out, nil
}

func extractRuleBackfillJSON(text string) string {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return text
	}
	return text[i : j+1]
}

func ruleBackfillObjectIndex(batch []*ruleBackfillTarget, objectID string) int {
	objectID = strings.TrimSpace(objectID)
	for i := range batch {
		if fmt.Sprintf("o%d", i+1) == objectID {
			return i
		}
	}
	return -1
}

func normalizeRuleBackfillCached(item ruleBackfillAnswerItem, lang string) ruleBackfillCached {
	situation := strings.TrimSpace(item.Situation)
	compact := strings.TrimSpace(item.CompactText)
	if norm.HasScriptContamination(situation, lang) {
		situation = ""
	}
	if norm.HasScriptContamination(compact, lang) {
		compact = ""
	}
	return ruleBackfillCached{
		Done:         true,
		Situation:    clipRuleBackfillRunes(situation, ruleBackfillSituationMax),
		ScenarioTags: entry.NormalizeScenarioTags(item.ScenarioTags),
		CompactText:  clipRuleBackfillRunes(compact, ruleBackfillCompactMax),
	}
}

func collectRuleBackfillTargets(st *store.State, ls *ledger.State, rep *RuleBackfillReport, lang string) []*ruleBackfillTarget {
	var targets []*ruleBackfillTarget
	ruleIDs := make([]string, 0, len(ls.Rules))
	for id := range ls.Rules {
		ruleIDs = append(ruleIDs, id)
	}
	sort.Strings(ruleIDs)
	for _, id := range ruleIDs {
		r := ls.Rules[id]
		if r == nil {
			continue
		}
		rep.RulesSeen++
		if r.MergedInto != "" || !r.Status.Live() {
			continue
		}
		needSituation := !r.UserEdited && strings.TrimSpace(r.Situation) == ""
		needTags := len(entry.NormalizeScenarioTags(r.ScenarioTags)) == 0
		needCompact := !r.UserEdited && r.Status != ledger.StatusHard && len(r.Poles) == 0 && ruleBackfillCompactVague(r.CompactText)
		if !needSituation && !needTags && !needCompact {
			continue
		}
		rep.RulesEligible++
		t := &ruleBackfillTarget{
			kind:          "rule",
			id:            r.ID,
			rule:          r,
			userEdited:    r.UserEdited,
			needSituation: needSituation,
			needTags:      needTags,
			needCompact:   needCompact,
		}
		t.hash = ruleBackfillHash("rule", r.ID, r.Kind, r.Scope, r.Text, r.Exception,
			lang, needCompact, r.UserEdited)
		t.object = ruleBackfillObject{
			Kind:           "rule",
			Scope:          r.Scope,
			Text:           clipRuleBackfillRunes(r.Text, ruleBackfillTextMax),
			Situation:      clipRuleBackfillRunes(r.Situation, ruleBackfillSituationMax),
			CompactText:    clipRuleBackfillRunes(r.CompactText, 120),
			Exception:      clipRuleBackfillRunes(r.Exception, 200),
			ScenarioTags:   entry.NormalizeScenarioTags(r.ScenarioTags),
			ViolationCount: r.ViolationCount,
			UserEdited:     r.UserEdited,
			NeedCompact:    needCompact,
		}
		targets = append(targets, t)
	}

	mappedEntries := map[string]bool{}
	for _, r := range ls.Rules {
		if r == nil {
			continue
		}
		for _, ids := range [][]string{r.EvidenceIDs, r.ViolationIDs, r.CounterIDs} {
			for _, eid := range ids {
				mappedEntries[eid] = true
				if base := ledger.BaseEntryID(eid); base != "" {
					mappedEntries[base] = true
				}
			}
		}
	}

	entryIDs := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		entryIDs = append(entryIDs, id)
	}
	sort.Strings(entryIDs)
	for _, id := range entryIDs {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		rep.EntriesSeen++
		if !e.Live() || e.Status != entry.Stable {
			continue
		}
		if e.Facet != entry.Workflow && e.Facet != entry.Judgement {
			continue
		}
		if strings.TrimSpace(e.LedgerRef) != "" || mappedEntries[e.ID] || mappedEntries[ledger.BaseEntryID(e.ID)] {
			continue
		}
		if entry.IsEphemeral(e) || entry.IsAdhocIncidentShell(e) {
			continue
		}
		userEdited := e.User != nil && strings.TrimSpace(e.User.Text) != ""
		if userEdited {
			rep.SkippedUserEdited++
			continue
		}
		needSituation := strings.TrimSpace(e.Situation) == ""
		needTags := len(entryScenarioTags(e.Flags)) == 0
		if !needSituation && !needTags {
			continue
		}
		rep.EntriesEligible++
		scope := entryScopeForBackfill(e)
		t := &ruleBackfillTarget{
			kind:          "entry",
			id:            e.ID,
			entry:         e,
			needSituation: needSituation,
			needTags:      needTags,
		}
		t.hash = ruleBackfillHash("entry", e.ID, string(e.Facet), e.Type, e.Text, e.Choice, e.Rejected,
			scope, e.Exception, lang, false, false)
		t.object = ruleBackfillObject{
			Kind:         "entry",
			Facet:        string(e.Facet),
			Type:         e.Type,
			Scope:        scope,
			Text:         clipRuleBackfillRunes(e.Text, ruleBackfillTextMax),
			Situation:    clipRuleBackfillRunes(e.Situation, ruleBackfillSituationMax),
			Exception:    clipRuleBackfillRunes(e.Exception, 200),
			Choice:       clipRuleBackfillRunes(e.Choice, 200),
			Rejected:     clipRuleBackfillRunes(e.Rejected, 200),
			ScenarioTags: entryScenarioTags(e.Flags),
		}
		targets = append(targets, t)
	}
	return targets
}

func entryScopeForBackfill(e *entry.Entry) string {
	if e == nil || len(e.Scopes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(e.Scopes))
	for _, sc := range e.Scopes {
		if sc.Name != "" {
			parts = append(parts, string(sc.Kind)+":"+sc.Name)
		}
	}
	return strings.Join(parts, ",")
}

func ruleBackfillCompactVague(compact string) bool {
	compact = strings.TrimSpace(compact)
	if compact == "" {
		return true
	}
	return len([]rune(compact)) < ruleBackfillCompactMinRunes
}

// assembleRuleBackfillCompact keeps an explicit exception verbatim and bounds the result to
// ruleBackfillCompactMax runes. A long exception that cannot fit is left untouched rather than
// truncated or silently dropped.
func assembleRuleBackfillCompact(candidate, exception, lang string) (string, bool) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return "", false
	}
	ex := strings.TrimSpace(exception)
	if ex == "" {
		return clipRuleBackfillRunes(candidate, ruleBackfillCompactMax), true
	}
	if strings.Contains(candidate, ex) {
		if len([]rune(candidate)) <= ruleBackfillCompactMax {
			return candidate, true
		}
		return "", false
	}
	prefix := "; exception: "
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh") {
		prefix = "；例外："
	}
	suffix := prefix + ex
	suffixRunes := len([]rune(suffix))
	if suffixRunes >= ruleBackfillCompactMax-4 {
		return "", false
	}
	bodyLimit := ruleBackfillCompactMax - suffixRunes
	body := strings.TrimRight(candidate, "。；; ")
	if len([]rune(body)) > bodyLimit {
		body = clipRuleBackfillRunes(body, bodyLimit)
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", false
	}
	return body + suffix, true
}

func selectRuleBackfillPending(targets []*ruleBackfillTarget, cache *ruleBackfillCache, rep *RuleBackfillReport) []*ruleBackfillTarget {
	pending := make([]*ruleBackfillTarget, 0, len(targets))
	for _, t := range targets {
		if cached, ok := cache.Items[t.hash]; ok && cached.Done {
			rep.CacheHits++
			cp := cached
			t.cached = &cp
			if ruleBackfillCachedApplicable(t, cached) {
				pending = append(pending, t)
			}
			continue
		}
		rep.CacheMisses++
		pending = append(pending, t)
	}
	return pending
}

func ruleBackfillCachedApplicable(t *ruleBackfillTarget, cached ruleBackfillCached) bool {
	if t == nil {
		return false
	}
	if t.needSituation && !t.userEdited && strings.TrimSpace(cached.Situation) != "" {
		return true
	}
	if t.needTags && len(entry.NormalizeScenarioTags(cached.ScenarioTags)) > 0 {
		return true
	}
	if t.needCompact && strings.TrimSpace(cached.CompactText) != "" {
		return true
	}
	return false
}

// applyRuleBackfillResult returns object-level update counts. It never touches Text,
// Exception, Evidence, User, or timestamps, and never writes a user-edited Situation.
func applyRuleBackfillResult(t *ruleBackfillTarget, meta ruleBackfillCached, lang string) (changed bool, situations, tags, compacts int) {
	if t == nil {
		return
	}
	metaTags := entry.NormalizeScenarioTags(meta.ScenarioTags)
	if t.kind == "rule" {
		r := t.rule
		if r == nil {
			return
		}
		if t.needSituation && !r.UserEdited && strings.TrimSpace(r.Situation) == "" && strings.TrimSpace(meta.Situation) != "" {
			r.Situation = clipRuleBackfillRunes(meta.Situation, ruleBackfillSituationMax)
			situations++
			changed = true
		}
		if t.needTags && len(entry.NormalizeScenarioTags(r.ScenarioTags)) == 0 && len(metaTags) > 0 {
			r.ScenarioTags = append([]string(nil), metaTags...)
			tags++
			changed = true
		} else {
			r.ScenarioTags = entry.NormalizeScenarioTags(r.ScenarioTags)
			if len(r.ScenarioTags) == 0 {
				r.ScenarioTags = nil
			}
		}
		if t.needCompact && !r.UserEdited && r.Status != ledger.StatusHard && len(r.Poles) == 0 &&
			strings.TrimSpace(meta.CompactText) != "" {
			if candidate, ok := assembleRuleBackfillCompact(meta.CompactText, r.Exception, lang); ok {
				r.CompactText = candidate
				compacts++
				changed = true
			}
		}
		return
	}

	e := t.entry
	if e == nil || (e.User != nil && strings.TrimSpace(e.User.Text) != "") {
		return
	}
	if t.needSituation && strings.TrimSpace(e.Situation) == "" && strings.TrimSpace(meta.Situation) != "" {
		e.Situation = clipRuleBackfillRunes(meta.Situation, ruleBackfillSituationMax)
		situations++
		changed = true
	}
	if t.needTags && len(entryScenarioTags(e.Flags)) == 0 && len(metaTags) > 0 {
		setEntryScenarioTags(e, metaTags)
		tags++
		changed = true
	}
	if e.Impact.Moment == "" {
		if moment := ruleBackfillMoment(e.Flags); moment != "" {
			e.Impact.Moment = moment
			changed = true
		}
	}
	return
}

// entryScenarioTags reads the entry-side scenario contract. entry.Entry has no persisted
// ScenarioTags or Subjects field, so canonical codes are kept in the existing open Flags
// slice as "scenario:<code>" values. Other flags and all evidence remain untouched.
func entryScenarioTags(flags []string) []string {
	return entry.EntryScenarioTags(flags)
}

func setEntryScenarioTags(e *entry.Entry, tags []string) {
	if e == nil {
		return
	}
	e.Flags = entry.SetEntryScenarioTags(e.Flags, tags)
}

func ruleBackfillMoment(flags []string) string {
	return entry.MomentFromScenarioTags(entryScenarioTags(flags))
}

func ruleBackfillHash(parts ...any) string {
	h := sha256.New()
	fmt.Fprintf(h, "schema=%d\nprompt=%s\n", RuleBackfillSchemaVersion, ruleBackfillPromptVersion)
	for _, part := range parts {
		var text string
		switch v := part.(type) {
		case string:
			text = v
		default:
			text = fmt.Sprint(v)
		}
		fmt.Fprintf(h, "%d:%s\x00", len(text), text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func loadRuleBackfillCache(path string) *ruleBackfillCache {
	cache := &ruleBackfillCache{
		Version:       ruleBackfillCacheVersion,
		PromptVersion: ruleBackfillPromptVersion,
		Items:         map[string]ruleBackfillCached{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cache
	}
	var disk ruleBackfillCache
	if json.Unmarshal(raw, &disk) != nil || disk.Version != ruleBackfillCacheVersion ||
		disk.PromptVersion != ruleBackfillPromptVersion || disk.Items == nil {
		return cache
	}
	cache.Items = disk.Items
	return cache
}

func saveRuleBackfillCache(path string, cache *ruleBackfillCache) error {
	if cache == nil {
		return nil
	}
	cache.Version = ruleBackfillCacheVersion
	cache.PromptVersion = ruleBackfillPromptVersion
	raw, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	return writeRuleBackfillAtomic0600(path, raw)
}

func backupRuleBackfillFile(path, stamp string) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	backup := path + ruleBackfillBackupSuffix + stamp
	if err := writeRuleBackfillAtomic0600(backup, raw); err != nil {
		return false, err
	}
	return true, nil
}

// writeRuleBackfillAtomic0600 writes checkpoints and backups through a dedicated temp prefix,
// fsyncs the file before rename, and never shares the applicability-merge temporary namespace.
func writeRuleBackfillAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".rule-backfill-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func clipRuleBackfillRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}
