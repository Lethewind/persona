package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	defaultInboxWindowBytes = 1024

	poolTierStanding   = "standing"
	poolTierC          = "tier_c"
	poolTierActivePool = "active_pool"
)

// hubRecallCandTrace records exact scoring, window rank, and byte-budget placement of one candidate entry
// for a single decisions_query tag call.
type hubRecallCandTrace struct {
	ID               string `json:"id"`
	Tier             string `json:"tier"`
	Standing         bool   `json:"standing"`
	Rank             int    `json:"rank"`
	FullMatch        bool   `json:"full_match"`
	MatchedTerms     int    `json:"matched_terms"`
	TotalTerms       int    `json:"total_terms"`
	SubjectHits      int    `json:"subject_hits"`
	ExactSubjectHits int    `json:"exact_subject_hits"`
	Score            int    `json:"score"`
	MatchTier        int    `json:"match_tier,omitempty"`
	Layer            string `json:"layer,omitempty"`
	WindowRank       int    `json:"window_rank"` // 1-based rank among sorted candidates
	TextBytes        int    `json:"text_bytes"`
	Selected         bool   `json:"selected"`
	DuplicateSkipped bool   `json:"duplicate_skipped,omitempty"`
	SkippedByBudget  bool   `json:"skipped_by_budget,omitempty"`
	ByteStart        int    `json:"byte_start,omitempty"`
	ByteEnd          int    `json:"byte_end,omitempty"`
	TruncatedAtByte  int    `json:"truncated_at_byte,omitempty"` // consumed bytes when skipped due to maxBytes
	RemainingBytes   int    `json:"remaining_bytes,omitempty"`
}

// hubRecallTagTrace records window-level statistics for one tag query (no raw tag strings emitted by default).
type hubRecallTagTrace struct {
	TagIndex          int                  `json:"tag_index"`
	TermCount         int                  `json:"term_count"`
	CandidatesTotal   int                  `json:"candidates_total"`
	SelectedCount     int                  `json:"selected_count"`
	UsedBytes         int                  `json:"used_bytes"`
	TruncatedCount    int                  `json:"truncated_count"`
	FirstTruncateByte int                  `json:"first_truncate_byte,omitempty"`
	TierCSelected     int                  `json:"tier_c_selected"`
	TierCShare        float64              `json:"tier_c_share"`
	TierCBytes        int                  `json:"tier_c_bytes"`
	TierCBytesShare   float64              `json:"tier_c_bytes_share"`
	Candidates        []hubRecallCandTrace `json:"-"`
}

// hubRecallWithTrace mirrors hubRecall (hardeval_people_recall.go) identically while capturing per-tag
// candidate rankings, byte offsets, truncation boundaries, and Tier C window occupancy.
func hubRecallWithTrace(pool []memsrc.Entry, tags []string, visible func(memsrc.Entry) bool, tierOf func(memsrc.Entry) string, maxBytes int) (string, []memsrc.Entry, []hubRecallTagTrace) {
	if len(tags) == 0 || maxBytes <= 0 {
		return "", nil, nil
	}
	if hubRecallSNRFromEnvironment() {
		return hubRecallSNRWithTrace(pool, tags, visible, tierOf, maxBytes)
	}
	if tierOf == nil {
		tierOf = func(e memsrc.Entry) string { return classifyPoolEntryTier(e, nil, nil) }
	}
	type scored struct {
		e            memsrc.Entry
		fullMatch    bool
		matchedTerms int
		subjectHits  int
		exactHits    int
		score        int
		order        int
	}
	matched := map[string]bool{}
	var lines []string
	var hits []memsrc.Entry
	traces := make([]hubRecallTagTrace, 0, len(tags))

	for tagIdx, rawTag := range tags {
		terms := hubRecallTerms(rawTag)
		tt := hubRecallTagTrace{
			TagIndex:  tagIdx,
			TermCount: len(terms),
		}
		if len(terms) == 0 {
			traces = append(traces, tt)
			continue
		}
		var cands []scored
		for i, e := range pool {
			if visible != nil && !visible(e) {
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
				subjectHits:  subj,
				exactHits:    exact,
				score:        exact*40 + subj*15 + m*10 + e.Rank,
				order:        len(pool) - 1 - i,
			})
		}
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
		tt.CandidatesTotal = len(cands)
		tt.Candidates = make([]hubRecallCandTrace, 0, len(cands))

		left := maxBytes
		used := 0
		budgetExhausted := false
		for idx, c := range cands {
			text := strings.TrimSpace(c.e.Text)
			tier := tierOf(c.e)
			ct := hubRecallCandTrace{
				ID:               c.e.ID,
				Tier:             tier,
				Standing:         c.e.Standing,
				Rank:             c.e.Rank,
				FullMatch:        c.fullMatch,
				MatchedTerms:     c.matchedTerms,
				TotalTerms:       len(terms),
				SubjectHits:      c.subjectHits,
				ExactSubjectHits: c.exactHits,
				Score:            c.score,
				WindowRank:       idx + 1,
				TextBytes:        len(text),
			}
			if budgetExhausted || len(text) > left {
				ct.SkippedByBudget = true
				ct.TruncatedAtByte = used
				ct.RemainingBytes = left
				tt.TruncatedCount++
				if tt.FirstTruncateByte == 0 {
					tt.FirstTruncateByte = used
				}
				tt.Candidates = append(tt.Candidates, ct)
				continue
			}
			ct.ByteStart = used
			used += len(text)
			left -= len(text)
			ct.ByteEnd = used
			ct.Selected = true
			tt.SelectedCount++
			if tier == poolTierC {
				tt.TierCSelected++
				tt.TierCBytes += len(text)
			}
			if !matched[c.e.ID] {
				matched[c.e.ID] = true
				lines = append(lines, fmt.Sprintf("- [%s] %s", c.e.ID, text))
				hits = append(hits, c.e)
			} else {
				ct.DuplicateSkipped = true
			}
			tt.Candidates = append(tt.Candidates, ct)
			if left == 0 {
				budgetExhausted = true
			}
		}
		tt.UsedBytes = used
		if tt.SelectedCount > 0 {
			tt.TierCShare = float64(tt.TierCSelected) / float64(tt.SelectedCount)
		}
		if tt.UsedBytes > 0 {
			tt.TierCBytesShare = float64(tt.TierCBytes) / float64(tt.UsedBytes)
		}
		traces = append(traces, tt)
	}
	if len(lines) == 0 {
		return "", nil, traces
	}
	return strings.Join(lines, "\n") + "\n", hits, traces
}

// classifyPoolEntryTier classifies a hubPool entry into standing, tier_c, or active_pool.
func classifyPoolEntryTier(e memsrc.Entry, daySt *store.State, slicedLedger *ledger.State) string {
	if e.Standing {
		return poolTierStanding
	}
	if strings.HasPrefix(e.ID, "hot:") ||
		strings.HasPrefix(e.ID, "project:rules:") ||
		strings.HasPrefix(e.ID, "project:anchors:") ||
		strings.HasPrefix(e.ID, "portrait:guardrail:") {
		return poolTierC
	}
	txt := strings.TrimSpace(e.Text)
	for _, pfx := range []string{"[7日纠正]", "[待沉淀]", "[待沉淀规矩]", "[项目:", "[项目规矩]", "[防误读边界]"} {
		if strings.HasPrefix(txt, pfx) {
			return poolTierC
		}
	}
	for _, s := range e.Subjects {
		sl := strings.ToLower(strings.TrimSpace(s))
		if sl == "tier:c" || strings.HasPrefix(sl, "tier:c") {
			return poolTierC
		}
	}
	if daySt != nil {
		if ent := daySt.Entries[e.ID]; ent != nil &&
			ent.Status != entry.Stable && ent.Status != entry.Shifting {
			return poolTierC
		}
	}
	if slicedLedger != nil {
		if r := slicedLedger.Rules[e.ID]; r != nil && r.Status == ledger.StatusProposed {
			return poolTierC
		}
	}
	return poolTierActivePool
}

// inboxWindowStats models Hub's 1 KiB mostImportantWithin Inbox background window.
type inboxWindowStats struct {
	MaxBytes         int      `json:"max_bytes"`
	UsedBytes        int      `json:"used_bytes"`
	SelectedCount    int      `json:"selected_count"`
	StandingCount    int      `json:"standing_count"`
	NonStandingCount int      `json:"non_standing_count"`
	TierCCount       int      `json:"tier_c_count"`
	SelectedIDs      []string `json:"selected_ids,omitempty"`
}

func simulateInboxWindow(pool []memsrc.Entry, tierOf func(memsrc.Entry) string, maxBytes int, nonStandingOnly bool) inboxWindowStats {
	if maxBytes <= 0 {
		maxBytes = defaultInboxWindowBytes
	}
	if tierOf == nil {
		tierOf = func(e memsrc.Entry) string { return classifyPoolEntryTier(e, nil, nil) }
	}
	st := inboxWindowStats{MaxBytes: maxBytes}
	left := maxBytes
	for _, e := range pool {
		if nonStandingOnly && e.Standing {
			continue
		}
		text := strings.TrimSpace(e.Text)
		if text == "" || len(text) > left {
			continue
		}
		left -= len(text)
		st.UsedBytes += len(text)
		st.SelectedCount++
		if e.Standing {
			st.StandingCount++
		} else {
			st.NonStandingCount++
		}
		if tierOf(e) == poolTierC {
			st.TierCCount++
		}
		st.SelectedIDs = append(st.SelectedIDs, e.ID)
		if left == 0 {
			break
		}
	}
	return st
}

// deliveryReplayTagPlan holds 0-model cached tag plans keyed by budget -> repeat -> incidentID -> tags.
type deliveryReplayTagPlan struct {
	Model   string                                    `json:"model,omitempty"`
	Source  string                                    `json:"source"`
	Repeats int                                       `json:"repeats"`
	Budgets map[string]map[string]map[string][]string `json:"budgets"` // budget -> repeatStr -> incidentID -> tags
}

// heModelCacheKey matches internal/model/cli.go key() byte-for-byte without touching internal/model.
func heModelCacheKey(mdl, system, schema, user string) string {
	h := sha256.New()
	for _, p := range []string{mdl, system, user, schema} {
		fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func loadTagPlanFromRun(runDir, cacheDir, memoriesPath, tagPlanPath, mdl string, budgets []string, repeats int, byDay map[string][]collabIncident, days []string) (*deliveryReplayTagPlan, int, int, error) {
	if strings.TrimSpace(tagPlanPath) != "" {
		raw, err := os.ReadFile(tagPlanPath)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("read -tag-plan: %w", err)
		}
		var plan deliveryReplayTagPlan
		if json.Unmarshal(raw, &plan) == nil && len(plan.Budgets) > 0 {
			if plan.Source == "" {
				plan.Source = "tag_plan_json"
			}
			if plan.Repeats <= 0 {
				plan.Repeats = max(1, repeats)
			}
			return &plan, 0, 0, nil
		}
		// Flat fallback: {"inc-id": ["tag1", ...]}
		var flat map[string][]string
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, 0, 0, fmt.Errorf("parse -tag-plan: %w", err)
		}
		plan = deliveryReplayTagPlan{
			Source:  "tag_plan_flat_json",
			Repeats: 1,
			Budgets: map[string]map[string]map[string][]string{},
		}
		for _, bk := range budgets {
			plan.Budgets[bk] = map[string]map[string][]string{"0": flat}
		}
		return &plan, len(flat), 0, nil
	}

	if runDir != "" {
		if cacheDir == "" {
			if fi, err := os.Stat(filepath.Join(runDir, "cache")); err == nil && fi.IsDir() {
				cacheDir = filepath.Join(runDir, "cache")
			}
		}
		if memoriesPath == "" {
			if ms, _ := filepath.Glob(filepath.Join(runDir, "collab-memories-*.json")); len(ms) > 0 {
				sort.Strings(ms)
				memoriesPath = ms[0]
			}
		}
		if mdl == "" || repeats <= 0 {
			if rs, _ := filepath.Glob(filepath.Join(runDir, "collab-*.json")); len(rs) > 0 {
				sort.Strings(rs)
				for _, p := range rs {
					base := filepath.Base(p)
					if strings.HasPrefix(base, "collab-memories-") || strings.HasPrefix(base, "collab-responses-") {
						continue
					}
					if raw, err := os.ReadFile(p); err == nil {
						var meta collabResult
						if json.Unmarshal(raw, &meta) == nil && meta.Model != "" {
							if mdl == "" {
								mdl = meta.Model
							}
							if repeats <= 0 && meta.Repeats > 0 {
								repeats = meta.Repeats
							}
							break
						}
					}
				}
			}
		}
	}
	if mdl == "" {
		mdl = "claude-sonnet-5-5"
	}
	if repeats <= 0 {
		repeats = 1
	}

	var memories map[string]string
	if memoriesPath != "" {
		raw, err := os.ReadFile(memoriesPath)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("read -memories %s: %w", memoriesPath, err)
		}
		if err := json.Unmarshal(raw, &memories); err != nil {
			return nil, 0, 0, fmt.Errorf("parse -memories %s: %w", memoriesPath, err)
		}
	}

	plan := &deliveryReplayTagPlan{
		Model:   mdl,
		Source:  "cache_exact",
		Repeats: repeats,
		Budgets: map[string]map[string]map[string][]string{},
	}
	hits, misses := 0, 0

	type q struct {
		ID        string `json:"id"`
		Situation string `json:"situation"`
	}

	if cacheDir != "" && len(memories) > 0 {
		for _, bk := range budgets {
			plan.Budgets[bk] = map[string]map[string][]string{}
			for r := 0; r < repeats; r++ {
				rk := fmt.Sprint(r)
				plan.Budgets[bk][rk] = map[string][]string{}
				for _, d := range days {
					mem := memories[bk+"/"+armDecisionsQuerySim+"/"+d]
					incs := byDay[d]
					for b := 0; b < len(incs); b += collabBatch {
						batch := incs[b:min(len(incs), b+collabBatch)]
						in := struct {
							Attempt    int    `json:"attempt,omitempty"`
							Memory     string `json:"memory"`
							Situations []q    `json:"situations"`
						}{Attempt: r, Memory: mem}
						for _, x := range batch {
							in.Situations = append(in.Situations, q{x.ID, x.Situation})
						}
						rawIn, _ := json.Marshal(in)
						k := heModelCacheKey(mdl, collabDecisionsQueryPrompt, collabDecisionsQuerySchema, string(rawIn))
						cf := filepath.Join(cacheDir, k+".json")
						bRaw, err := os.ReadFile(cf)
						if err != nil {
							misses++
							continue
						}
						var cached struct {
							Text string `json:"text"`
						}
						if json.Unmarshal(bRaw, &cached) != nil || cached.Text == "" {
							misses++
							continue
						}
						var out struct {
							Queries []struct {
								ID   string   `json:"id"`
								Tags []string `json:"tags"`
							} `json:"queries"`
						}
						if json.Unmarshal([]byte(cached.Text), &out) != nil {
							misses++
							continue
						}
						hits++
						for _, item := range out.Queries {
							tags := item.Tags
							if len(tags) > 3 {
								tags = tags[:3]
							}
							plan.Budgets[bk][rk][item.ID] = tags
						}
					}
				}
			}
		}
	}

	// Fallback to memories header ("tags=a, b\n...") when cache misses occurred or cacheDir was absent.
	if (hits == 0 || misses > 0) && len(memories) > 0 {
		usedFallback := false
		for _, bk := range budgets {
			if plan.Budgets[bk] == nil {
				plan.Budgets[bk] = map[string]map[string][]string{}
			}
			if plan.Budgets[bk]["0"] == nil {
				plan.Budgets[bk]["0"] = map[string][]string{}
			}
			for _, d := range days {
				for _, inc := range byDay[d] {
					if _, ok := plan.Budgets[bk]["0"][inc.ID]; ok {
						continue
					}
					val, ok := memories[bk+"/"+armDecisionsQuerySim+"/"+inc.ID]
					if !ok {
						continue
					}
					firstLine := val
					if nl := strings.IndexByte(val, '\n'); nl >= 0 {
						firstLine = val[:nl]
					}
					if strings.HasPrefix(firstLine, "tags=") {
						rawTags := strings.TrimSpace(strings.TrimPrefix(firstLine, "tags="))
						var tags []string
						if rawTags != "" {
							for _, p := range strings.Split(rawTags, ", ") {
								if p = strings.TrimSpace(p); p != "" {
									tags = append(tags, p)
								}
							}
						}
						plan.Budgets[bk]["0"][inc.ID] = tags
						usedFallback = true
					}
				}
			}
		}
		if hits == 0 && usedFallback {
			plan.Source = "memories_header"
			plan.Repeats = 1
		} else if usedFallback {
			plan.Source = "cache_plus_memories_fallback"
		}
	}

	if hits == 0 && plan.Source == "cache_exact" {
		return nil, hits, misses, errors.New("could not resolve any cached collabQueryPlan tags (provide -run-dir, -cache-dir + -memories, or -tag-plan)")
	}
	return plan, hits, misses, nil
}

// deliveryReplayCaseReport holds per-incident 0-model replay diagnostics (metadata only: no raw quotes or tags).
type deliveryReplayCaseReport struct {
	ID                  string                  `json:"id"`
	Day                 string                  `json:"day"`
	HasPriorMemory      bool                    `json:"has_prior_memory"`
	TargetCategories    []string                `json:"target_categories,omitempty"`
	TargetIDs           []string                `json:"target_ids,omitempty"`
	LineageIDsCount     int                     `json:"lineage_ids_count"`
	AdmittedToPool      bool                    `json:"admitted_to_pool"`
	AdmittedIDs         []string                `json:"admitted_ids,omitempty"`
	WithheldIDs         []string                `json:"withheld_ids,omitempty"`
	WithheldReasons     map[string]string       `json:"withheld_reasons,omitempty"`
	TagCount            int                     `json:"tag_count"`
	TagTraces           []hubRecallTagTrace     `json:"tag_traces,omitempty"`
	BestMatchedTerms    int                     `json:"best_matched_terms"`
	BestTotalTerms      int                     `json:"best_total_terms"`
	BestFullMatch       bool                    `json:"best_full_match"`
	BestWindowRank      int                     `json:"best_window_rank"` // 1-based; 0 = did not match any term
	BestScore           int                     `json:"best_score"`
	BestEntryRank       int                     `json:"best_entry_rank"`
	BestTargetID        string                  `json:"best_target_id,omitempty"`
	BestByteStart       int                     `json:"best_byte_start,omitempty"`
	BestByteEnd         int                     `json:"best_byte_end,omitempty"`
	TruncatedAtByte     int                     `json:"truncated_at_byte,omitempty"` // byte offset if skipped by maxBytes
	SkippedByBudget     bool                    `json:"skipped_by_budget,omitempty"`
	DeliveredInStanding bool                    `json:"delivered_in_standing"`
	DeliveredInEntity   bool                    `json:"delivered_in_entity,omitempty"`
	DeliveredInRecall   bool                    `json:"delivered_in_recall"`
	Delivered           bool                    `json:"delivered"`
	DeliveredRate       float64                 `json:"delivered_rate"` // mean across repeats
	DeliveredIDs        []string                `json:"delivered_ids,omitempty"`
	EntityHitCount      int                     `json:"entity_hit_count,omitempty"`
	EntityBytes         int                     `json:"entity_bytes,omitempty"`
	RecallBytes         int                     `json:"recall_bytes"`
	RecallHitCount      int                     `json:"recall_hit_count"`
	RecallTierCCount    int                     `json:"recall_tier_c_count"`
	RecallTierCShare    float64                 `json:"recall_tier_c_share"`
	MaxCallBytes        int                     `json:"max_call_bytes,omitempty"`
	WithinTurnDups      *hubWithinTurnDupCounts `json:"within_turn_dups,omitempty"`
	BaselineDelivered   *bool                   `json:"baseline_delivered,omitempty"`
	Displaced           bool                    `json:"displaced,omitempty"`
	Gained              bool                    `json:"gained,omitempty"`
}

// deliveryReplayBudgetSummary summarizes one budget's 0-model replay and delivery gate checks.
type deliveryReplayBudgetSummary struct {
	Budget                    int                        `json:"budget"`
	TotalIncidents            int                        `json:"total_incidents"`
	PriorMemoryIncidents      int                        `json:"prior_memory_incidents"`
	PoolSizeMean              int                        `json:"pool_size_mean"`
	PoolTierCMean             int                        `json:"pool_tier_c_mean"`
	AdmittedPriorCount        int                        `json:"admitted_prior_count"`
	WithheldPriorCount        int                        `json:"withheld_prior_count"`
	WithheldReasonCounts      map[string]int             `json:"withheld_reason_counts,omitempty"`
	DeliveredRepeat0Count     int                        `json:"delivered_repeat0_count"`
	DeliveredAnyRepeatCount   int                        `json:"delivered_any_repeat_count"`
	DeliveredMeanCount        float64                    `json:"delivered_mean_count"`
	DeliveredStandingCount    int                        `json:"delivered_standing_count"`
	DeliveredEntityCount      int                        `json:"delivered_entity_count,omitempty"`
	DeliveredRecallCount      int                        `json:"delivered_recall_count"`
	MatchedButTruncatedCount  int                        `json:"matched_but_truncated_count"`
	AdmittedButUnmatchedCount int                        `json:"admitted_but_unmatched_count"`
	NonEmptyTagWindows        int                        `json:"non_empty_tag_windows"`
	TierCShareMedian          float64                    `json:"tier_c_share_median"`
	TierCShareP90             float64                    `json:"tier_c_share_p90"`
	TierCShareMax             float64                    `json:"tier_c_share_max"`
	InboxAllMaxTierC          int                        `json:"inbox_all_max_tier_c"`
	InboxNonStandingMaxTierC  int                        `json:"inbox_non_standing_max_tier_c"`
	InboxByDay                map[string]inboxDayPair    `json:"inbox_by_day,omitempty"`
	BaselineSource            string                     `json:"baseline_source,omitempty"`
	BaselineDeliveredCount    int                        `json:"baseline_delivered_count,omitempty"`
	DisplacementCount         int                        `json:"displacement_count"`
	DisplacedIDs              []string                   `json:"displaced_ids,omitempty"`
	GainedIDs                 []string                   `json:"gained_ids,omitempty"`
	RetainedIDs               []string                   `json:"retained_ids,omitempty"`
	PerCallBudgetBytes        int                        `json:"per_call_budget_bytes,omitempty"`
	MaxCallBytes              int                        `json:"max_call_bytes,omitempty"`
	WithinTurnDups            *hubWithinTurnDupCounts    `json:"within_turn_dups,omitempty"`
	Arm0WithinTurnDups        *hubWithinTurnDupCounts    `json:"arm0_within_turn_dups,omitempty"`
	DeliveryMetrics           *RankAwareDeliveryMetrics  `json:"delivery_metrics,omitempty"`
	GatePass                  bool                       `json:"gate_pass"`
	GateChecks                map[string]bool            `json:"gate_checks"`
	Cases                     []deliveryReplayCaseReport `json:"cases"`
}

type inboxDayPair struct {
	All         inboxWindowStats `json:"all"`
	NonStanding inboxWindowStats `json:"non_standing"`
}

type deliveryReplayReport struct {
	Label            string                                 `json:"label"`
	ArmMode          string                                 `json:"arm_mode,omitempty"`
	TagSource        string                                 `json:"tag_source"`
	TargetResolution string                                 `json:"target_resolution,omitempty"`
	Model            string                                 `json:"model,omitempty"`
	Repeats          int                                    `json:"repeats"`
	PromoteMode      string                                 `json:"promote_mode"`
	SliceBy          string                                 `json:"slice_by"`
	MaxBytes         int                                    `json:"max_bytes"`
	InboxBytes       int                                    `json:"inbox_bytes"`
	CacheHits        int                                    `json:"cache_hits"`
	CacheMisses      int                                    `json:"cache_misses"`
	ByBudget         map[string]deliveryReplayBudgetSummary `json:"by_budget"`
}

func expandTargetLineageIDs(targets []string, fullSt, daySt *store.State, fullLedger, slicedLedger *ledger.State) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, tid := range targets {
		add(tid)
		for _, st := range []*store.State{daySt, fullSt} {
			if st == nil {
				continue
			}
			if e := st.Entries[tid]; e != nil {
				add(e.LedgerRef)
				add(e.Parent)
				for _, m := range e.Members {
					add(m)
				}
			}
		}
		for _, ls := range []*ledger.State{slicedLedger, fullLedger} {
			if ls == nil {
				continue
			}
			if r := ls.Rules[tid]; r != nil {
				for _, evID := range r.EvidenceIDs {
					add(evID)
				}
				if r.MergedInto != "" {
					add(r.MergedInto)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func diagnoseWithheldReason(id string, fullSt, daySt *store.State, fullLedger, slicedLedger *ledger.State, f heFilter, day string, sliceBy string) string {
	if fullLedger != nil {
		if r := fullLedger.Rules[id]; r != nil {
			if slicedLedger == nil || slicedLedger.Rules[id] == nil {
				return "ledger_after_cutoff_or_filtered"
			}
			sr := slicedLedger.Rules[id]
			switch sr.Status {
			case ledger.StatusProposed:
				return "ledger_proposed_not_exported"
			case ledger.StatusRetired, ledger.StatusDemoted:
				return "ledger_retired_or_demoted"
			default:
				if sr.Scope != "" && sr.Scope != "global" {
					return "ledger_non_global_scope"
				}
				return "ledger_not_in_pool"
			}
		}
	}
	if fullSt != nil {
		if orig := fullSt.Entries[id]; orig != nil {
			if heEntrySliceDay(orig, sliceBy) >= day || f.entryOutWithSlice(fullSt, orig, day, sliceBy) {
				return "l0_after_cutoff_or_filtered"
			}
			if len(orig.Cats()) > 0 || orig.OriginSpace != "" {
				return "l0_sensitive_or_space"
			}
			e := orig
			if daySt != nil && daySt.Entries[id] != nil {
				e = daySt.Entries[id]
			}
			switch e.Status {
			case entry.Candidate:
				return "l0_status_candidate"
			case entry.Dormant:
				return "l0_status_dormant"
			case entry.Retired:
				return "l0_status_retired"
			case entry.Shifting:
				return "l0_status_shifting"
			}
			if daySt != nil && !memsrc.Pageable(daySt, e) {
				return "l0_not_pageable"
			}
			if stStatus := memsrc.StatusInState(daySt, e); stStatus != "active" {
				return "l0_protocol_status_" + stStatus
			}
			return "capped_or_tombstoned"
		}
	}
	return "missing_from_snapshot"
}

func targetInStandingText(lineageIDs []string, standingNorm string, daySt *store.State, slicedLedger *ledger.State) bool {
	if standingNorm == "" {
		return false
	}
	for _, id := range lineageIDs {
		var texts []string
		if daySt != nil {
			if e := daySt.Entries[id]; e != nil {
				texts = append(texts, e.Shown(), e.Text)
			}
		}
		if slicedLedger != nil {
			if r := slicedLedger.Rules[id]; r != nil {
				texts = append(texts, r.Text, r.CompactText)
			}
		}
		for _, t := range texts {
			nq := norm.Q(t)
			rs := []rune(nq)
			if len(rs) < 10 {
				continue
			}
			probe := string(rs[:min(len(rs), 22)])
			if strings.Contains(standingNorm, probe) {
				return true
			}
		}
	}
	return false
}

func loadBaselineReplayDelivered(path, bk string) (map[string]bool, string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, "", nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var rep deliveryReplayReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, "", fmt.Errorf("parse -baseline %s: %w", path, err)
	}
	bs, ok := rep.ByBudget[bk]
	if !ok {
		return nil, "", nil
	}
	out := make(map[string]bool, len(bs.Cases))
	for _, c := range bs.Cases {
		out[c.ID] = c.Delivered
	}
	return out, "baseline_replay:" + filepath.Base(path), nil
}

// isAttributionCategorySpec reports whether s is a category-level descriptor
// (e.g. "L0:behavior/stable", "L0:assistant_note/stable", "ledger:proposed") rather than
// a concrete snapshot entry/rule ID.
func isAttributionCategorySpec(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "L0:") {
		rest := strings.TrimPrefix(s, "L0:")
		return strings.Contains(rest, "/")
	}
	if strings.HasPrefix(s, "ledger:") {
		rest := strings.TrimPrefix(s, "ledger:")
		switch rest {
		case string(ledger.StatusProposed), string(ledger.StatusActive), string(ledger.StatusHard),
			string(ledger.StatusRetired), string(ledger.StatusDemoted):
			return true
		}
	}
	return false
}

func matchL0CategorySpec(e *entry.Entry, spec string) bool {
	if e == nil || !strings.HasPrefix(spec, "L0:") {
		return false
	}
	rest := strings.TrimPrefix(spec, "L0:")
	originSpec, statusSpec, ok := strings.Cut(rest, "/")
	if !ok {
		return false
	}
	if string(e.Status) != statusSpec {
		return false
	}
	eo := e.Origin
	if eo == "" {
		eo = entry.Behavior
	}
	if originSpec == string(entry.OriginAssistantNote) {
		return entry.IsAssistantNote(eo)
	}
	return string(eo) == originSpec
}

func matchLedgerCategorySpec(r *ledger.LedgerRule, spec string) bool {
	if r == nil || !strings.HasPrefix(spec, "ledger:") {
		return false
	}
	return string(r.Status) == strings.TrimPrefix(spec, "ledger:")
}

type deliveryLexIndex struct {
	entryToks map[string][]string
	ruleToks  map[string][]string
	idf       map[string]float64
}

func bagToTokenSlice(bag f1TokenBag) []string {
	n := len(bag.cjkBi) + len(bag.words)
	if n == 0 {
		return nil
	}
	out := make([]string, 0, n)
	for k := range bag.cjkBi {
		out = append(out, "c:"+k)
	}
	for k := range bag.words {
		out = append(out, "w:"+k)
	}
	return out
}

func bagToTokenSet(bag f1TokenBag) map[string]bool {
	out := make(map[string]bool, len(bag.cjkBi)+len(bag.words))
	for k := range bag.cjkBi {
		out["c:"+k] = true
	}
	for k := range bag.words {
		out["w:"+k] = true
	}
	return out
}

func buildDeliveryLexIndex(st *store.State, ls *ledger.State) *deliveryLexIndex {
	idx := &deliveryLexIndex{
		entryToks: map[string][]string{},
		ruleToks:  map[string][]string{},
		idf:       map[string]float64{},
	}
	df := map[string]int{}
	totalDocs := 0
	if st != nil {
		for id, e := range st.Entries {
			if e == nil {
				continue
			}
			txt := strings.Join([]string{e.Text, e.Situation, e.Choice, e.Why, e.Object}, " ")
			toks := bagToTokenSlice(extractF1Tokens(txt))
			if len(toks) == 0 {
				continue
			}
			idx.entryToks[id] = toks
			totalDocs++
			for _, t := range toks {
				df[t]++
			}
		}
	}
	if ls != nil {
		for id, r := range ls.Rules {
			if r == nil {
				continue
			}
			txt := strings.Join([]string{r.Text, r.CompactText}, " ")
			toks := bagToTokenSlice(extractF1Tokens(txt))
			if len(toks) == 0 {
				continue
			}
			idx.ruleToks[id] = toks
			totalDocs++
			for _, t := range toks {
				df[t]++
			}
		}
	}
	n := float64(max(1, totalDocs))
	for tok, c := range df {
		idx.idf[tok] = math.Log((n+1.0)/(float64(c)+1.0)) + 1.0
	}
	return idx
}

func (idx *deliveryLexIndex) score(docToks []string, mwSet, sitSet map[string]bool) float64 {
	if idx == nil || len(docToks) == 0 {
		return 0
	}
	var sc float64
	for _, t := range docToks {
		w := idx.idf[t]
		if w == 0 {
			w = 1.0
		}
		if mwSet[t] {
			sc += 2.0 * w
		}
		if sitSet[t] {
			sc += w
		}
	}
	return sc
}

func resolveTargetsForIncident(
	inc collabIncident,
	rawMatched []string,
	explicitTargets map[string][]string,
	idx *deliveryLexIndex,
	fullSt *store.State,
	slicedLedger *ledger.State,
	dayF heFilter,
	day, sliceBy string,
	hasPrior bool,
) (targetIDs []string, targetCats []string, mode string) {
	if explicitTargets != nil {
		if ids, ok := explicitTargets[inc.ID]; ok {
			out := slices.Clone(ids)
			sort.Strings(out)
			return out, nil, "explicit_ids"
		}
	}

	var concrete []string
	catCounts := map[string]int{}
	for _, m := range rawMatched {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if isAttributionCategorySpec(m) {
			catCounts[m]++
			targetCats = append(targetCats, m)
		} else {
			concrete = append(concrete, m)
		}
	}

	if len(catCounts) == 0 && len(concrete) > 0 {
		sort.Strings(concrete)
		return concrete, nil, "explicit_ids"
	}

	seen := map[string]bool{}
	addID := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			targetIDs = append(targetIDs, id)
		}
	}
	for _, id := range concrete {
		addID(id)
	}

	mwSet := bagToTokenSet(extractF1Tokens(inc.Mistake + " " + inc.Want))
	sitSet := bagToTokenSet(extractF1Tokens(inc.Situation))

	type scoredCand struct {
		id string
		sc float64
	}
	rankAndPick := func(cands []scoredCand, k int) {
		slices.SortFunc(cands, func(a, b scoredCand) int {
			if a.sc != b.sc {
				if a.sc > b.sc {
					return -1
				}
				return 1
			}
			return strings.Compare(a.id, b.id)
		})
		for i := 0; i < len(cands) && i < k; i++ {
			addID(cands[i].id)
		}
	}

	if len(catCounts) > 0 && idx != nil {
		var cats []string
		for c := range catCounts {
			cats = append(cats, c)
		}
		sort.Strings(cats)
		for _, cat := range cats {
			k := catCounts[cat]
			var cands []scoredCand
			if strings.HasPrefix(cat, "L0:") && fullSt != nil {
				for id, e := range fullSt.Entries {
					if e == nil || heEntrySliceDay(e, sliceBy) >= day || dayF.entryOutWithSlice(fullSt, e, day, sliceBy) {
						continue
					}
					if !matchL0CategorySpec(e, cat) {
						continue
					}
					if sc := idx.score(idx.entryToks[id], mwSet, sitSet); sc > 0 {
						cands = append(cands, scoredCand{id: id, sc: sc})
					}
				}
			} else if strings.HasPrefix(cat, "ledger:") && slicedLedger != nil {
				for id, r := range slicedLedger.Rules {
					if r == nil || !matchLedgerCategorySpec(r, cat) {
						continue
					}
					if sc := idx.score(idx.ruleToks[id], mwSet, sitSet); sc > 0 {
						cands = append(cands, scoredCand{id: id, sc: sc})
					}
				}
			}
			rankAndPick(cands, k)
		}
		sort.Strings(targetIDs)
		if len(concrete) > 0 {
			return targetIDs, targetCats, "mixed"
		}
		return targetIDs, targetCats, "category_lexical"
	}

	// Pure lexical fallback when no attribution/targets were supplied and hasPrior is true.
	if hasPrior && idx != nil {
		var cands []scoredCand
		if fullSt != nil {
			for id, e := range fullSt.Entries {
				if e == nil || heEntrySliceDay(e, sliceBy) >= day || dayF.entryOutWithSlice(fullSt, e, day, sliceBy) {
					continue
				}
				if sc := idx.score(idx.entryToks[id], mwSet, sitSet); sc >= 6.0 {
					cands = append(cands, scoredCand{id: id, sc: sc})
				}
			}
		}
		if slicedLedger != nil {
			for id, r := range slicedLedger.Rules {
				if r == nil {
					continue
				}
				if sc := idx.score(idx.ruleToks[id], mwSet, sitSet); sc >= 6.0 {
					cands = append(cands, scoredCand{id: id, sc: sc})
				}
			}
		}
		rankAndPick(cands, 3)
		sort.Strings(targetIDs)
		return targetIDs, nil, "lexical_fallback"
	}
	return nil, nil, ""
}

func paginatePoolFromBundle(bundle heV05DayBundle, budget int) []memsrc.Entry {
	var all []memsrc.Entry
	seen := map[string]bool{}
	after := ""
	for range hubRecallPagesMost {
		res, _, err := memsrc.HubPageWith(bundle.daySt, nil, bundle.extras, memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         hubRecallPageLimit,
			After:         after,
			ResidentBytes: budget,
			AsOfDay:       bundle.asOfDay,
		})
		if err != nil {
			break
		}
		for _, e := range res.Entries {
			if seen[e.ID] || e.Status != "active" || strings.TrimSpace(e.Text) == "" {
				continue
			}
			seen[e.ID] = true
			all = append(all, e)
		}
		if !res.HasMore || res.After == "" || res.After == after {
			break
		}
		after = res.After
	}
	slices.SortStableFunc(all, func(x, y memsrc.Entry) int {
		if x.Standing != y.Standing {
			if x.Standing {
				return -1
			}
			return 1
		}
		return cmp.Compare(y.Rank, x.Rank)
	})
	return all
}

func loadExplicitTargetsFile(path string) (map[string][]string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read -targets %s: %w", path, err)
	}
	var out map[string][]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse -targets %s: %w", path, err)
	}
	return out, nil
}

// hardevalDeliveryReplay executes a 0-model-call replay of hubRecall using cached collabQueryPlan tags,
// emitting per-incident admission, term matches, window rank, truncation byte offsets, Tier C shares,
// Inbox 1 KiB Tier C occupancy, and displacement counts vs baseline.
func hardevalDeliveryReplay(args []string) error {
	fs := flag.NewFlagSet("hardeval delivery-replay", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	ovPath := fs.String("overview", "", "optional overview state JSON")
	ledgerPath := fs.String("ledger", "", "optional ledger-state.json (read only)")
	portraitPath := fs.String("portrait", "", "optional portrait.json (read only)")
	includePeopleFlag := fs.Bool("include-people-portraits", false, "expose Focus people dual-channel exports (defaults to true when -ledger or -portrait is set)")
	casesPath := fs.String("cases", "", "path to collab.json (defaults to <run-dir>/collab.json)")
	runDir := fs.String("run-dir", "", "existing collab-run directory containing cache/ and collab-memories-*.json")
	cacheDir := fs.String("cache-dir", "", "optional explicit collab-run cache directory")
	memoriesPath := fs.String("memories", "", "optional explicit collab-memories-*.json path")
	tagPlanPath := fs.String("tag-plan", "", "optional explicit JSON tag-plan file (bypasses cache lookup)")
	exportTagPlan := fs.String("export-tag-plan", "", "optional path to write resolved tag-plan JSON (local only)")
	mdl := fs.String("model", "", "answering model name used for cache key matching (auto-detected from -run-dir if empty)")
	repeatsFlag := fs.Int("repeats", 0, "number of cached repeats to replay (0 = auto-detect from -run-dir, else 1)")
	budgetsSpec := fs.String("budgets", "16384", "comma-separated memory budgets in bytes")
	standingAllocFlag := fs.String("standing-alloc", standingAllocV06, "standing budget allocator: v05 | v06")
	maxBytes := fs.Int("max-bytes", decisionsQueryMaxBytes, "per-tag decisions_query byte budget")
	inboxBytes := fs.Int("inbox-bytes", defaultInboxWindowBytes, "Inbox mostImportantWithin byte window")
	attrPath := fs.String("attribution", "", "optional failure-attribution.json (provides target memory IDs or categories and baseline delivery)")
	targetsPath := fs.String("targets", "", "optional JSON mapping incident_id -> [target_entry_ids...] (overrides category lexical resolution)")
	exportTargetsPath := fs.String("export-targets", "", "optional path to write resolved anonymous incident_id -> [target_entry_ids...] JSON")
	baselinePath := fs.String("baseline", "", "optional prior delivery-replay-*.json for displacement comparison")
	sliceByFlag := fs.String("slice-by", sliceByFirstSeen, "entry temporal slicing field: first_seen | ingested_at")
	gateMinDel := fs.Int("gate-min-delivered", 14, "delivery gate threshold: minimum prior-memory incidents delivered")
	gateMaxDisp := fs.Int("gate-max-displacement", 0, "delivery gate threshold: maximum baseline-delivered incidents displaced")
	gateMaxTierCMed := fs.Float64("gate-max-tierc-median", 0.50, "delivery gate threshold: maximum median Tier C share in non-empty tag windows")
	gateMaxInboxTierC := fs.Int("gate-max-inbox-tierc", 1, "delivery gate threshold: maximum Tier C items in Inbox 1 KiB window")
	enforceGate := fs.Bool("enforce-gate", false, "return non-zero error if any delivery gate threshold fails")
	armV8Flag := fs.Bool("arm-v8", false, "run v0.8 mirror Arm-V8 (turn dedup + project match)")
	projectMapPath := fs.String("project-map", "", "optional JSON mapping incident_id -> explicit project slug for project recall")
	outDir := fs.String("out", "", "optional directory to write delivery-replay-<label>.{json,md}")
	label := fs.String("label", "replay", "output label")
	promoteModeFlag := addPromoteModeFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*statePath) == "" {
		return errors.New("-state is required")
	}
	projectMap, err := loadProjectMapFile(*projectMapPath)
	if err != nil {
		return err
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	standingAlloc, err := parseStandingAlloc(*standingAllocFlag, evalModeV06)
	if err != nil {
		return err
	}
	sliceBy, err := parseSliceBy(*sliceByFlag)
	if err != nil {
		return err
	}
	cPath := strings.TrimSpace(*casesPath)
	if cPath == "" && strings.TrimSpace(*runDir) != "" {
		cPath = filepath.Join(*runDir, "collab.json")
	}
	if cPath == "" {
		return errors.New("-cases or -run-dir (containing collab.json) is required")
	}

	set, err := readCollabSetFile(cPath)
	if err != nil {
		return err
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	ls, err := loadLedgerFile(*ledgerPath)
	if err != nil {
		return err
	}
	pt, err := loadPortraitFile(*portraitPath)
	if err != nil {
		return err
	}
	ov, _, err := heInputs(*ovPath, "")
	if err != nil {
		return err
	}
	attr, err := loadFailureAttribution(*attrPath)
	if err != nil {
		return err
	}
	explicitTargets, err := loadExplicitTargetsFile(*targetsPath)
	if err != nil {
		return err
	}
	lexIdx := buildDeliveryLexIndex(st, ls)
	resolvedTargetsOut := map[string][]string{}
	resolutionModes := map[string]bool{}

	var budgets []string
	for _, bs := range strings.Split(*budgetsSpec, ",") {
		b := 0
		fmt.Sscan(strings.TrimSpace(bs), &b)
		if b > 0 {
			budgets = append(budgets, fmt.Sprint(b))
		}
	}
	if len(budgets) == 0 {
		return errors.New("empty -budgets")
	}

	byDay := map[string][]collabIncident{}
	for _, x := range set.Incidents {
		byDay[x.Day] = append(byDay[x.Day], x)
	}
	var days []string
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)

	plan, cacheHits, cacheMisses, err := loadTagPlanFromRun(
		strings.TrimSpace(*runDir),
		strings.TrimSpace(*cacheDir),
		strings.TrimSpace(*memoriesPath),
		strings.TrimSpace(*tagPlanPath),
		strings.TrimSpace(*mdl),
		budgets,
		*repeatsFlag,
		byDay,
		days,
	)
	if err != nil {
		return err
	}
	if p := strings.TrimSpace(*exportTagPlan); p != "" {
		b, _ := json.MarshalIndent(plan, "", "  ")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return fmt.Errorf("write -export-tag-plan: %w", err)
		}
	}

	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: parseIncludePeopleFlag(fs, *includePeopleFlag, *ledgerPath, *portraitPath),
		SourceState:            st,
		PromoteMode:            promoteMode,
		SliceBy:                sliceBy,
	}

	armMode := "arm-0"
	if *armV8Flag {
		armMode = "arm-v8"
	}
	rep := deliveryReplayReport{
		Label:       *label,
		ArmMode:     armMode,
		TagSource:   plan.Source,
		Model:       plan.Model,
		Repeats:     plan.Repeats,
		PromoteMode: promoteMode,
		SliceBy:     sliceBy,
		MaxBytes:    *maxBytes,
		InboxBytes:  *inboxBytes,
		CacheHits:   cacheHits,
		CacheMisses: cacheMisses,
		ByBudget:    map[string]deliveryReplayBudgetSummary{},
	}

	var gateFailures []string
	// Build per-day bundles once and reuse across budgets for exact parity and lower memory/runtime.
	budgetSums := make(map[string]*deliveryReplayBudgetSummary, len(budgets))
	budgetBaseDel := make(map[string]map[string]bool, len(budgets))
	budgetTierCShares := make(map[string][]float64, len(budgets))
	budgetRankCases := make(map[string][]DeliveryRankCaseInput, len(budgets))
	budgetPoolSizeSum := make(map[string]int, len(budgets))
	budgetPoolTierCSum := make(map[string]int, len(budgets))
	budgetDups := make(map[string]*hubWithinTurnDupCounts, len(budgets))
	budgetArm0Dups := make(map[string]*hubWithinTurnDupCounts, len(budgets))

	for _, bk := range budgets {
		budget := 0
		fmt.Sscan(bk, &budget)
		sum := &deliveryReplayBudgetSummary{
			Budget:               budget,
			TotalIncidents:       len(set.Incidents),
			WithheldReasonCounts: map[string]int{},
			InboxByDay:           map[string]inboxDayPair{},
			PerCallBudgetBytes:   *maxBytes,
			GateChecks:           map[string]bool{},
		}
		budgetDups[bk] = &hubWithinTurnDupCounts{}
		if *armV8Flag {
			budgetArm0Dups[bk] = &hubWithinTurnDupCounts{}
		}
		if strings.TrimSpace(*baselinePath) != "" {
			bd, src, berr := loadBaselineReplayDelivered(*baselinePath, bk)
			if berr != nil {
				return berr
			}
			budgetBaseDel[bk] = bd
			sum.BaselineSource = src
		} else if attr != nil {
			cellKey := bk + "/" + armDecisionsQuerySim
			bd := map[string]bool{}
			found := false
			for _, r := range attr.Rows {
				if c, ok := r.Cells[cellKey]; ok {
					found = true
					bd[r.ID] = c.Delivered
				}
			}
			if found {
				budgetBaseDel[bk] = bd
				sum.BaselineSource = "attribution:" + cellKey
			}
		}
		budgetSums[bk] = sum
	}

	for _, d := range days {
		memguard.EnsureHeadroomThrottled()
		dayF := collabDayFilter(byDay[d])
		dayF.sliceBy = sliceBy
		dayBundle := buildHeV05DayBundle(st, ov, dayF, d, asOfDayForCutoff(st, d), v05)
		var slicedLedger *ledger.State
		if v05.Ledger != nil {
			slicedLedger = sliceLedgerBeforeAsOf(v05.Ledger, st, dayF, d, dayBundle.asOfDay)
		}
		var resRawLines []string
		if standingAlloc == standingAllocV06 && v05.enabled() {
			resRawLines = compileV05ResidentLines(dayBundle.daySt, dayBundle.extras, memsrc.MaxResidentBytes, dayBundle.asOfDay)
		}

		tierOf := func(e memsrc.Entry) string {
			return classifyPoolEntryTier(e, dayBundle.daySt, slicedLedger)
		}

		// Resolve per-incident targets once per day (independent of budget).
		type dayTargetInfo struct {
			hasPrior   bool
			targetIDs  []string
			targetCats []string
			lineageIDs []string
			lineageSet map[string]bool
		}
		dayTargets := make(map[string]dayTargetInfo, len(byDay[d]))
		for _, inc := range byDay[d] {
			var rawMatched []string
			hasPrior := false
			if explicitTargets != nil {
				if ids, ok := explicitTargets[inc.ID]; ok {
					hasPrior = len(ids) > 0
				}
			}
			if attr != nil {
				if row := attr.ByID[inc.ID]; row != nil {
					rawMatched = row.Matched
					if len(rawMatched) > 0 {
						hasPrior = true
					}
				}
			} else if explicitTargets == nil {
				hasPrior = inc.PriorMemory || hasPriorRuleMemory(st, inc)
			}
			targetIDs, targetCats, mode := resolveTargetsForIncident(
				inc, rawMatched, explicitTargets, lexIdx, st, slicedLedger, dayF, d, sliceBy, hasPrior,
			)
			if mode != "" {
				resolutionModes[mode] = true
			}
			if len(targetIDs) > 0 {
				resolvedTargetsOut[inc.ID] = slices.Clone(targetIDs)
			}
			lineageIDs := expandTargetLineageIDs(targetIDs, st, dayBundle.daySt, ls, slicedLedger)
			lineageSet := make(map[string]bool, len(lineageIDs))
			for _, lid := range lineageIDs {
				lineageSet[lid] = true
			}
			dayTargets[inc.ID] = dayTargetInfo{
				hasPrior:   hasPrior,
				targetIDs:  targetIDs,
				targetCats: targetCats,
				lineageIDs: lineageIDs,
				lineageSet: lineageSet,
			}
		}

		for _, bk := range budgets {
			budget := 0
			fmt.Sscan(bk, &budget)
			sum := budgetSums[bk]
			baseDelivered := budgetBaseDel[bk]

			var pool []memsrc.Entry
			if v05.enabled() {
				pool = paginatePoolFromBundle(dayBundle, budget)
			} else {
				pool = collabHubPoolAllWithV05(st, ov, dayF, d, budget, v05)
			}
			var standingText string
			if standingAlloc == standingAllocV06 && v05.enabled() {
				standingText = repackStandingLinesV06(resRawLines, budget)
			} else {
				mems := collabMemoriesForRun(st, ov, nil, dayF, d, budget, v05, standingAlloc)
				standingText = mems["resident"]
			}
			standingNorm := norm.Q(standingText)
			standingLines := splitNonEmptyLines(standingText)
			standIDsMap, standTextsMap := standingIDsAndTextsFromPool(pool, nil, standingLines)

			poolByID := make(map[string]memsrc.Entry, len(pool))
			dayTierC := 0
			for _, e := range pool {
				poolByID[e.ID] = e
				if tierOf(e) == poolTierC {
					dayTierC++
				}
			}
			budgetPoolSizeSum[bk] += len(pool)
			budgetPoolTierCSum[bk] += dayTierC

			inboxAll := simulateInboxWindow(pool, tierOf, *inboxBytes, false)
			inboxNonStand := simulateInboxWindow(pool, tierOf, *inboxBytes, true)
			sum.InboxByDay[d] = inboxDayPair{All: inboxAll, NonStanding: inboxNonStand}
			if inboxAll.TierCCount > sum.InboxAllMaxTierC {
				sum.InboxAllMaxTierC = inboxAll.TierCCount
			}
			if inboxNonStand.TierCCount > sum.InboxNonStandingMaxTierC {
				sum.InboxNonStandingMaxTierC = inboxNonStand.TierCCount
			}

			for _, inc := range byDay[d] {
				ti := dayTargets[inc.ID]
				hasPrior := ti.hasPrior
				targetIDs := ti.targetIDs
				lineageIDs := ti.lineageIDs
				lineageSet := ti.lineageSet
				if hasPrior {
					sum.PriorMemoryIncidents++
				}

				cr := deliveryReplayCaseReport{
					ID:               inc.ID,
					Day:              inc.Day,
					HasPriorMemory:   hasPrior,
					TargetCategories: ti.targetCats,
					TargetIDs:        targetIDs,
					LineageIDsCount:  len(lineageIDs),
					WithheldReasons:  map[string]string{},
				}
				for _, tid := range targetIDs {
					if e, ok := poolByID[tid]; ok {
						cr.AdmittedIDs = append(cr.AdmittedIDs, tid)
						if e.Standing {
							cr.DeliveredInStanding = true
							cr.DeliveredIDs = append(cr.DeliveredIDs, tid)
						}
					} else {
						cr.WithheldIDs = append(cr.WithheldIDs, tid)
						reason := diagnoseWithheldReason(tid, st, dayBundle.daySt, ls, slicedLedger, dayF, d, sliceBy)
						cr.WithheldReasons[tid] = reason
						if hasPrior {
							sum.WithheldReasonCounts[reason]++
						}
					}
				}
				// Check if any 1-hop lineage ID is admitted / standing even if primary target ID was not directly in pool.
				for _, lid := range lineageIDs {
					if e, ok := poolByID[lid]; ok {
						if !slices.Contains(cr.AdmittedIDs, lid) {
							cr.AdmittedIDs = append(cr.AdmittedIDs, lid)
						}
						if e.Standing {
							cr.DeliveredInStanding = true
							if !slices.Contains(cr.DeliveredIDs, lid) {
								cr.DeliveredIDs = append(cr.DeliveredIDs, lid)
							}
						}
					}
				}
				if !cr.DeliveredInStanding && len(lineageIDs) > 0 {
					if targetInStandingText(lineageIDs, standingNorm, dayBundle.daySt, slicedLedger) {
						cr.DeliveredInStanding = true
					}
				}
				cr.AdmittedToPool = len(cr.AdmittedIDs) > 0
				if len(cr.WithheldReasons) == 0 {
					cr.WithheldReasons = nil
				}

				delRepeats := 0
				anyRepeatDel := false
				var repeat0Hits []memsrc.Entry
				var repeat0EntHits []memsrc.Entry
				for r := 0; r < plan.Repeats; r++ {
					rk := fmt.Sprint(r)
					tags := plan.Budgets[bk][rk][inc.ID]
					var recText string
					var hits []memsrc.Entry
					var tagTraces []hubRecallTagTrace
					var entHits []memsrc.Entry
					var repDups hubWithinTurnDupCounts
					var repMaxCallBytes int
					var v8Turn hubArmV8TurnResult

					if *armV8Flag {
						expProj := ""
						if projectMap != nil {
							expProj = projectMap[inc.ID]
						}
						v8Turn = hubReplayTurnArmV8(
							fmt.Sprintf("replay-%s-r%d-%s", bk, r, inc.ID),
							pool,
							hubVisible,
							nil,
							standingLines,
							inc.Situation,
							tags,
							expProj,
							tierOf,
							*maxBytes,
						)
						recText = v8Turn.RecallText
						hits = v8Turn.RecallHits
						tagTraces = v8Turn.CallTagTraces
						entHits = v8Turn.Context.EntityEntries
						repDups = v8Turn.DupCounts
						repMaxCallBytes = v8Turn.MaxCallBytes
					} else {
						recText, hits, tagTraces = hubRecallWithTrace(pool, tags, hubVisible, tierOf, *maxBytes)
						_, a0Ent, _ := hubMainEntityMemorySection(pool, hubVisible, standIDsMap, standTextsMap, inc.Situation, hubMainEntityMaxBytes)
						repDups, repMaxCallBytes = hubRecallArm0PerCallStats(pool, tags, hubVisible, standIDsMap, standTextsMap, a0Ent, *maxBytes)
					}
					if r == 0 {
						repeat0Hits = hits
						repeat0EntHits = entHits
					}
					repDelRecall := false
					repDelEnt := false
					var repDelIDs []string
					for _, h := range entHits {
						if lineageSet[h.ID] {
							repDelEnt = true
							repDelIDs = append(repDelIDs, h.ID)
						}
					}
					for _, h := range hits {
						if lineageSet[h.ID] {
							repDelRecall = true
							repDelIDs = append(repDelIDs, h.ID)
						}
					}
					if cr.DeliveredInStanding || repDelEnt || repDelRecall {
						delRepeats++
						anyRepeatDel = true
					}
					for _, tt := range tagTraces {
						if tt.SelectedCount > 0 {
							budgetTierCShares[bk] = append(budgetTierCShares[bk], tt.TierCShare)
						}
					}
					if r == 0 {
						cr.TagCount = len(tags)
						cr.TagTraces = tagTraces
						cr.RecallBytes = len(recText)
						cr.RecallHitCount = len(hits)
						cr.MaxCallBytes = repMaxCallBytes
						dCopy := repDups
						cr.WithinTurnDups = &dCopy
						budgetDups[bk].Add(repDups)
						if repMaxCallBytes > sum.MaxCallBytes {
							sum.MaxCallBytes = repMaxCallBytes
						}
						if *armV8Flag {
							_, a0Ent, _ := hubMainEntityMemorySection(pool, hubVisible, standIDsMap, standTextsMap, inc.Situation, hubMainEntityMaxBytes)
							a0Dup, _ := hubRecallArm0PerCallStats(pool, tags, hubVisible, standIDsMap, standTextsMap, a0Ent, *maxBytes)
							budgetArm0Dups[bk].Add(a0Dup)
							cr.EntityHitCount = len(entHits)
							cr.EntityBytes = v8Turn.Context.EntityBytes
							cr.DeliveredInEntity = repDelEnt
						}
						tierCHits := 0
						for _, h := range hits {
							if tierOf(h) == poolTierC {
								tierCHits++
							}
						}
						cr.RecallTierCCount = tierCHits
						if len(hits) > 0 {
							cr.RecallTierCShare = float64(tierCHits) / float64(len(hits))
						}
						cr.DeliveredInRecall = repDelRecall
						for _, id := range repDelIDs {
							if !slices.Contains(cr.DeliveredIDs, id) {
								cr.DeliveredIDs = append(cr.DeliveredIDs, id)
							}
						}
						for _, tt := range tagTraces {
							for _, ct := range tt.Candidates {
								if !lineageSet[ct.ID] {
									continue
								}
								better := cr.BestWindowRank == 0 ||
									(ct.Selected && !cr.DeliveredInRecall) ||
									(ct.MatchedTerms > cr.BestMatchedTerms) ||
									(ct.MatchedTerms == cr.BestMatchedTerms && ct.WindowRank < cr.BestWindowRank)
								if better {
									cr.BestTargetID = ct.ID
									cr.BestMatchedTerms = ct.MatchedTerms
									cr.BestTotalTerms = ct.TotalTerms
									cr.BestFullMatch = ct.FullMatch
									cr.BestWindowRank = ct.WindowRank
									cr.BestScore = ct.Score
									cr.BestEntryRank = ct.Rank
									cr.BestByteStart = ct.ByteStart
									cr.BestByteEnd = ct.ByteEnd
									cr.TruncatedAtByte = ct.TruncatedAtByte
									cr.SkippedByBudget = ct.SkippedByBudget
								}
							}
						}
					}
				}
				cr.Delivered = cr.DeliveredInStanding || cr.DeliveredInEntity || cr.DeliveredInRecall
				cr.DeliveredRate = float64(delRepeats) / float64(max(1, plan.Repeats))

				if hasPrior {
					if cr.AdmittedToPool {
						sum.AdmittedPriorCount++
					} else {
						sum.WithheldPriorCount++
					}
					if cr.Delivered {
						sum.DeliveredRepeat0Count++
					}
					if anyRepeatDel {
						sum.DeliveredAnyRepeatCount++
					}
					sum.DeliveredMeanCount += cr.DeliveredRate
					if cr.DeliveredInStanding {
						sum.DeliveredStandingCount++
					}
					if cr.DeliveredInEntity {
						sum.DeliveredEntityCount++
					}
					if cr.DeliveredInRecall {
						sum.DeliveredRecallCount++
					}
					if !cr.Delivered && cr.AdmittedToPool {
						if cr.SkippedByBudget && cr.BestWindowRank > 0 {
							sum.MatchedButTruncatedCount++
						} else if cr.BestWindowRank == 0 {
							sum.AdmittedButUnmatchedCount++
						}
					}
				}

				if baseDelivered != nil {
					bd := baseDelivered[inc.ID]
					cr.BaselineDelivered = &bd
					if bd {
						sum.BaselineDeliveredCount++
					}
					if bd && !cr.Delivered {
						cr.Displaced = true
						sum.DisplacementCount++
						sum.DisplacedIDs = append(sum.DisplacedIDs, inc.ID)
					} else if !bd && cr.Delivered {
						cr.Gained = true
						sum.GainedIDs = append(sum.GainedIDs, inc.ID)
					} else if bd && cr.Delivered {
						sum.RetainedIDs = append(sum.RetainedIDs, inc.ID)
					}
				}
				sum.Cases = append(sum.Cases, cr)
				if len(targetIDs) > 0 {
					var standIDs []string
					for _, e := range pool {
						if e.Standing && hubVisible(e) {
							standIDs = append(standIDs, e.ID)
						}
					}
					standCov := expandDeliveredIDs(dayBundle.daySt, slicedLedger, dayBundle.dayOv, standIDs)
					if cr.DeliveredInStanding {
						for _, tid := range targetIDs {
							standCov[tid] = true
						}
					}
					entCov := expandEntryLineCoverage(dayBundle.daySt, slicedLedger, dayBundle.dayOv, repeat0EntHits)
					for idx, h := range repeat0EntHits {
						if lineageSet[h.ID] {
							if entCov[idx] == nil {
								entCov[idx] = map[string]bool{}
							}
							for _, tid := range targetIDs {
								entCov[idx][tid] = true
							}
						}
					}
					recCov := expandEntryLineCoverage(dayBundle.daySt, slicedLedger, dayBundle.dayOv, repeat0Hits)
					for idx, h := range repeat0Hits {
						if lineageSet[h.ID] {
							if recCov[idx] == nil {
								recCov[idx] = map[string]bool{}
							}
							for _, tid := range targetIDs {
								recCov[idx][tid] = true
							}
						}
					}
					budgetRankCases[bk] = append(budgetRankCases[bk], DeliveryRankCaseInput{
						CaseID:          inc.ID,
						Facets:          resolveTargetFacets(st, ls, ov, targetIDs),
						TargetIDs:       targetIDs,
						StandingCovered: standCov,
						EntityLines:     entCov,
						RecallLines:     recCov,
					})
				}
			}
		}
	}

	if len(resolutionModes) == 1 {
		for m := range resolutionModes {
			rep.TargetResolution = m
		}
	} else if len(resolutionModes) > 1 {
		rep.TargetResolution = "mixed"
	}
	if p := strings.TrimSpace(*exportTargetsPath); p != "" {
		b, _ := json.MarshalIndent(resolvedTargetsOut, "", "  ")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return fmt.Errorf("write -export-targets: %w", err)
		}
	}

	for _, bk := range budgets {
		sum := budgetSums[bk]
		if len(days) > 0 {
			sum.PoolSizeMean = budgetPoolSizeSum[bk] / len(days)
			sum.PoolTierCMean = budgetPoolTierCSum[bk] / len(days)
		}
		sort.Slice(sum.Cases, func(i, j int) bool {
			if sum.Cases[i].Day != sum.Cases[j].Day {
				return sum.Cases[i].Day < sum.Cases[j].Day
			}
			return sum.Cases[i].ID < sum.Cases[j].ID
		})
		shares := budgetTierCShares[bk]
		sum.NonEmptyTagWindows = len(shares)
		if len(shares) > 0 {
			sort.Float64s(shares)
			sum.TierCShareMedian = sortedPercentile(shares, 0.50)
			sum.TierCShareP90 = sortedPercentile(shares, 0.90)
			sum.TierCShareMax = shares[len(shares)-1]
		}
		if d := budgetDups[bk]; d != nil {
			dc := *d
			sum.WithinTurnDups = &dc
		}
		if *armV8Flag {
			if d0 := budgetArm0Dups[bk]; d0 != nil {
				dc0 := *d0
				sum.Arm0WithinTurnDups = &dc0
			}
		}
		if rcases := budgetRankCases[bk]; len(rcases) > 0 {
			dm := computeRankAwareDeliveryMetrics(rcases)
			sum.DeliveryMetrics = &dm
		}

		// Evaluate 0-model delivery replay gate criteria.
		inboxTierCMax := max(sum.InboxAllMaxTierC, sum.InboxNonStandingMaxTierC)
		sum.GateChecks["min_delivered"] = sum.DeliveredRepeat0Count >= *gateMinDel
		sum.GateChecks["max_displacement"] = sum.DisplacementCount <= *gateMaxDisp
		sum.GateChecks["max_tierc_median"] = sum.TierCShareMedian <= *gateMaxTierCMed
		sum.GateChecks["max_inbox_tierc"] = inboxTierCMax <= *gateMaxInboxTierC
		sum.GatePass = sum.GateChecks["min_delivered"] &&
			sum.GateChecks["max_displacement"] &&
			sum.GateChecks["max_tierc_median"] &&
			sum.GateChecks["max_inbox_tierc"]
		if !sum.GatePass {
			gateFailures = append(gateFailures, fmt.Sprintf("budget=%s(delivered=%d<%d or disp=%d>%d or tierC_med=%.2f>%.2f or inbox=%d>%d)",
				bk, sum.DeliveredRepeat0Count, *gateMinDel, sum.DisplacementCount, *gateMaxDisp,
				sum.TierCShareMedian, *gateMaxTierCMed, inboxTierCMax, *gateMaxInboxTierC))
		}
		rep.ByBudget[bk] = *sum
	}

	md := formatDeliveryReplayMarkdown(rep, *gateMinDel, *gateMaxDisp, *gateMaxTierCMed, *gateMaxInboxTierC)
	if dir := strings.TrimSpace(*outDir); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "delivery-replay-"+*label+".json"), b, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "delivery-replay-"+*label+".md"), []byte(md), 0o600); err != nil {
			return err
		}
	}
	fmt.Print(md)
	if *enforceGate && len(gateFailures) > 0 {
		return fmt.Errorf("delivery-replay gate failed: %s", strings.Join(gateFailures, "; "))
	}
	return nil
}

func formatDeliveryReplayMarkdown(rep deliveryReplayReport, minDel, maxDisp int, maxTierCMed float64, maxInboxTierC int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# hardeval delivery-replay (%s)\n\n", rep.Label)
	fmt.Fprintf(&b, "- tag_source: `%s` (model=%s, repeats=%d, cache_hits=%d, cache_misses=%d)",
		rep.TagSource, rep.Model, rep.Repeats, rep.CacheHits, rep.CacheMisses)
	if rep.TargetResolution != "" {
		fmt.Fprintf(&b, " | target_resolution: `%s`", rep.TargetResolution)
	}
	fmt.Fprintf(&b, "\n")
	fmt.Fprintf(&b, "- arm_mode: `%s` | promote_mode: `%s` | slice_by: `%s` | recall_max_bytes: %d | inbox_window_bytes: %d\n",
		rep.ArmMode, rep.PromoteMode, rep.SliceBy, rep.MaxBytes, rep.InboxBytes)

	var bks []string
	for bk := range rep.ByBudget {
		bks = append(bks, bk)
	}
	sort.Slice(bks, func(i, j int) bool { return len(bks[i]) < len(bks[j]) || len(bks[i]) == len(bks[j]) && bks[i] < bks[j] })

	for _, bk := range bks {
		s := rep.ByBudget[bk]
		fmt.Fprintf(&b, "\n## budget %s bytes\n\n", bk)
		fmt.Fprintf(&b, "| metric | value |\n|---|---|\n")
		fmt.Fprintf(&b, "| total / prior-memory incidents | %d / %d |\n", s.TotalIncidents, s.PriorMemoryIncidents)
		fmt.Fprintf(&b, "| hubPool mean size (Tier C mean) | %d (%d) |\n", s.PoolSizeMean, s.PoolTierCMean)
		fmt.Fprintf(&b, "| prior-memory admitted / withheld | %d / %d |\n", s.AdmittedPriorCount, s.WithheldPriorCount)
		fmt.Fprintf(&b, "| delivered (repeat-0 / any-repeat / mean) | **%d** / %d / %.2f (standing=%d, recall=%d) |\n",
			s.DeliveredRepeat0Count, s.DeliveredAnyRepeatCount, s.DeliveredMeanCount, s.DeliveredStandingCount, s.DeliveredRecallCount)
		if dm := s.DeliveryMetrics; dm != nil && dm.CasesWithTargets > 0 {
			fmt.Fprintf(&b, "| rank-aware delivery (n=%d) | EDR=%.1f%%, PDR@5=%.1f%%, PDR@10=%.1f%%, MRR=%.4f, SNR_lines=%.3f (%d/%d) |\n",
				dm.CasesWithTargets, 100*dm.EDR, 100*dm.PDR5, 100*dm.PDR10, dm.MRRDelivery, dm.SNRLines, dm.DynamicTargetLines, dm.DynamicTotalLines)
		}
		if s.WithinTurnDups != nil {
			fmt.Fprintf(&b, "| within-turn duplicates (stand/ent/cross/total) | %d / %d / %d / **%d** (max_call_bytes=%d / %d) |\n",
				s.WithinTurnDups.StandingInRecall, s.WithinTurnDups.EntityInRecall,
				s.WithinTurnDups.CrossCallInRecall, s.WithinTurnDups.Total, s.MaxCallBytes, s.PerCallBudgetBytes)
		}
		fmt.Fprintf(&b, "| admitted but not delivered (truncated / unmatched) | %d / %d |\n",
			s.MatchedButTruncatedCount, s.AdmittedButUnmatchedCount)
		fmt.Fprintf(&b, "| tag window Tier C share (median / p90 / max, n=%d) | %.1f%% / %.1f%% / %.1f%% |\n",
			s.NonEmptyTagWindows, 100*s.TierCShareMedian, 100*s.TierCShareP90, 100*s.TierCShareMax)
		fmt.Fprintf(&b, "| Inbox %d B max Tier C items (all / non-standing) | %d / %d |\n",
			rep.InboxBytes, s.InboxAllMaxTierC, s.InboxNonStandingMaxTierC)
		if s.BaselineSource != "" {
			fmt.Fprintf(&b, "| baseline comparison (%s) | base_del=%d, retained=%d, gained=%d, **displaced=%d** |\n",
				s.BaselineSource, s.BaselineDeliveredCount, len(s.RetainedIDs), len(s.GainedIDs), s.DisplacementCount)
		}
		fmt.Fprintf(&b, "| delivery gate (del>=%d, disp<=%d, tierC_med<=%.0f%%, inbox<=%d) | pass=%v (%v) |\n",
			minDel, maxDisp, 100*maxTierCMed, maxInboxTierC, s.GatePass, s.GateChecks)

		if len(s.WithheldReasonCounts) > 0 {
			var rks []string
			for k := range s.WithheldReasonCounts {
				rks = append(rks, k)
			}
			sort.Strings(rks)
			fmt.Fprintf(&b, "\n### withheld reasons (target IDs across prior-memory incidents)\n\n| reason | count |\n|---|---:|\n")
			for _, k := range rks {
				fmt.Fprintf(&b, "| `%s` | %d |\n", k, s.WithheldReasonCounts[k])
			}
		}

		fmt.Fprintf(&b, "\n### per-incident replay (prior-memory cases, repeat 0)\n\n")
		fmt.Fprintf(&b, "| id | day | admitted | del | stand/rec | best_terms | win_rank | trunc_byte | tierC_share | disp |\n|---|---|---|---|---|---:|---:|---:|---:|---|\n")
		for _, c := range s.Cases {
			if !c.HasPriorMemory {
				continue
			}
			terms := "-"
			if c.BestTotalTerms > 0 {
				terms = fmt.Sprintf("%d/%d", c.BestMatchedTerms, c.BestTotalTerms)
			}
			winRank := "-"
			if c.BestWindowRank > 0 {
				winRank = fmt.Sprint(c.BestWindowRank)
			}
			trunc := "-"
			if c.SkippedByBudget {
				trunc = fmt.Sprintf("%dB", c.TruncatedAtByte)
			} else if c.BestByteEnd > 0 {
				trunc = fmt.Sprintf("in[%d..%d]", c.BestByteStart, c.BestByteEnd)
			}
			disp := "-"
			if c.Displaced {
				disp = "DISPLACED"
			} else if c.Gained {
				disp = "GAINED"
			}
			fmt.Fprintf(&b, "| `%s` | %s | %v | %v | %v/%v | %s | %s | %s | %.0f%% | %s |\n",
				c.ID, c.Day, c.AdmittedToPool, c.Delivered, c.DeliveredInStanding, c.DeliveredInRecall,
				terms, winRank, trunc, 100*c.RecallTierCShare, disp)
		}
	}
	return b.String()
}
