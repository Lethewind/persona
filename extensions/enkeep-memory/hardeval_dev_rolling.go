package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// --- v0.8 Rank-Aware Delivery Metrics ---

// DeliveryRankCaseInput describes one incident's target set and delivered memory layers:
//   - Layer 1: Standing (global resident set)
//   - Layer 2: EntitySection (entity-triggered section, 1-based display order)
//   - Layer 3: Recall (concatenated decisions_query lines, 1-based display order)
type DeliveryRankCaseInput struct {
	CaseID          string
	Facets          []string
	TargetIDs       []string
	StandingCovered map[string]bool
	EntityLines     []map[string]bool
	RecallLines     []map[string]bool
}

// FacetDeliveryMetrics holds per-facet delivery counts and rank-aware delivery rates (for V8-P3 six-facet parity).
type FacetDeliveryMetrics struct {
	Facet          string  `json:"facet"`
	CasesCount     int     `json:"cases_count"`
	DeliveredCount int     `json:"delivered_count"`
	EDR            float64 `json:"edr"`
	PDR5           float64 `json:"pdr_at_5"`
	PDR10          float64 `json:"pdr_at_10"`
	MRRDelivery    float64 `json:"mrr_delivery"`
}

// RankAwareDeliveryMetrics holds the pre-registered v0.8 rank-aware delivery metrics:
//   - EDR: Effective Delivery Rate (target hit in Standing ∪ Entity ∪ Recall)
//   - PDR@5 / PDR@10: Prominent Delivery Rate (hit in Standing / Entity, or Recall lines 1..5 / 1..10)
//   - MRR_delivery: Mean Reciprocal Rank (r=1 for Standing/Entity; r=earliest 1-based Recall pos; 0 if missed)
//   - SNR_lines: total target-matching dynamic lines / total injected dynamic lines (Entity + Recall)
//   - ByFacet: per-facet EDR / PDR@5 / PDR@10 / MRR_delivery breakdown
type RankAwareDeliveryMetrics struct {
	CasesWithTargets   int                             `json:"cases_with_targets"`
	DeliveredCount     int                             `json:"delivered_count"`
	StandingHits       int                             `json:"standing_hits"`
	EntityHits         int                             `json:"entity_hits"`
	RecallOnlyHits     int                             `json:"recall_only_hits"`
	EDR                float64                         `json:"edr"`
	PDR5Count          int                             `json:"pdr_at_5_count"`
	PDR5               float64                         `json:"pdr_at_5"`
	PDR10Count         int                             `json:"pdr_at_10_count"`
	PDR10              float64                         `json:"pdr_at_10"`
	MRRDelivery        float64                         `json:"mrr_delivery"`
	DynamicTargetLines int                             `json:"dynamic_target_lines"`
	DynamicTotalLines  int                             `json:"dynamic_total_lines"`
	SNRLines           float64                         `json:"snr_lines"`
	ByFacet            map[string]FacetDeliveryMetrics `json:"by_facet,omitempty"`
}

func targetSetFromIDs(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			out[id] = true
		}
	}
	return out
}

func lineHitsTarget(cov, targets map[string]bool) bool {
	if len(cov) == 0 || len(targets) == 0 {
		return false
	}
	for tid := range targets {
		if cov[tid] {
			return true
		}
	}
	return false
}

// resolveTargetFacets returns the deduplicated sorted facets for targetIDs using st, ls, and ov.
func resolveTargetFacets(st *store.State, ls *ledger.State, ov *overview.State, targetIDs []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		f = strings.ToLower(strings.TrimSpace(f))
		if f == "" || seen[f] {
			return
		}
		seen[f] = true
		out = append(out, f)
	}
	for _, tid := range targetIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			continue
		}
		if st != nil {
			if e := st.Entries[tid]; e != nil && e.Facet != "" {
				add(string(e.Facet))
				continue
			}
		}
		if ls != nil {
			if r := ls.Rules[tid]; r != nil {
				resolved := false
				for _, evID := range r.EvidenceIDs {
					base := ledger.BaseEntryID(evID)
					if st != nil {
						if e := st.Entries[base]; e != nil && e.Facet != "" {
							add(string(e.Facet))
							resolved = true
							break
						}
					}
				}
				if !resolved {
					switch r.Kind {
					case ledger.KindGuardrail, ledger.KindCognitivePattern:
						add(string(entry.Persona))
					case ledger.KindPrinciple:
						add(string(entry.Judgement))
					default:
						add(string(entry.Interaction))
					}
				}
				continue
			}
		}
		if ov != nil {
			if p := ov.Patterns[tid]; p != nil && p.Facet != "" {
				add(p.Facet)
				continue
			}
		}
		switch {
		case strings.HasPrefix(tid, "person:") || strings.HasPrefix(tid, "p-"):
			add(string(entry.People))
		case strings.HasPrefix(tid, "portrait:") || strings.HasPrefix(tid, "pt-") || strings.HasPrefix(tid, "profile:") || strings.HasPrefix(tid, "lg-") || strings.HasPrefix(tid, "lp-"):
			add(string(entry.Persona))
		case strings.HasPrefix(tid, "w-"):
			add(string(entry.Workflow))
		case strings.HasPrefix(tid, "t-"):
			add(string(entry.Tools))
		case strings.HasPrefix(tid, "j-"):
			add(string(entry.Judgement))
		case strings.HasPrefix(tid, "i-") || strings.HasPrefix(tid, "lr-"):
			add(string(entry.Interaction))
		}
	}
	if len(out) == 0 && len(targetIDs) > 0 {
		out = []string{"unknown"}
	}
	sort.Strings(out)
	return out
}

// expandEntryLineCoverage converts each delivered memsrc.Entry line into its expanded lineage ID set.
func expandEntryLineCoverage(st *store.State, ls *ledger.State, ov *overview.State, entries []memsrc.Entry) []map[string]bool {
	if len(entries) == 0 {
		return nil
	}
	out := make([]map[string]bool, len(entries))
	for i, e := range entries {
		out[i] = expandDeliveredIDs(st, ls, ov, []string{e.ID})
	}
	return out
}

// computeRankAwareDeliveryMetrics computes EDR, PDR@5, PDR@10, MRR_delivery, SNR_lines, and per-facet EDR
// across all cases that carry at least one ground-truth target ID.
func computeRankAwareDeliveryMetrics(cases []DeliveryRankCaseInput) RankAwareDeliveryMetrics {
	var m RankAwareDeliveryMetrics
	type facetAccum struct {
		cases     int
		delivered int
		pdr5      int
		pdr10     int
		rrSum     float64
	}
	byFacet := map[string]*facetAccum{}
	var rrSum float64

	for _, c := range cases {
		targets := targetSetFromIDs(c.TargetIDs)
		if len(targets) == 0 {
			continue
		}
		m.CasesWithTargets++

		inStanding := lineHitsTarget(c.StandingCovered, targets)
		inEntity := false
		for _, cov := range c.EntityLines {
			m.DynamicTotalLines++
			if lineHitsTarget(cov, targets) {
				inEntity = true
				m.DynamicTargetLines++
			}
		}
		earliestRecallPos := 0
		for idx, cov := range c.RecallLines {
			m.DynamicTotalLines++
			if lineHitsTarget(cov, targets) {
				m.DynamicTargetLines++
				if earliestRecallPos == 0 {
					earliestRecallPos = idx + 1 // 1-based line position
				}
			}
		}

		inProminentSection := inStanding || inEntity
		delivered := inProminentSection || earliestRecallPos > 0
		pdr5 := inProminentSection || (earliestRecallPos > 0 && earliestRecallPos <= 5)
		pdr10 := inProminentSection || (earliestRecallPos > 0 && earliestRecallPos <= 10)

		rr := 0.0
		switch {
		case inProminentSection:
			rr = 1.0
		case earliestRecallPos > 0:
			rr = 1.0 / float64(earliestRecallPos)
		}

		if delivered {
			m.DeliveredCount++
		}
		if inStanding {
			m.StandingHits++
		}
		if inEntity {
			m.EntityHits++
		}
		if !inProminentSection && earliestRecallPos > 0 {
			m.RecallOnlyHits++
		}
		if pdr5 {
			m.PDR5Count++
		}
		if pdr10 {
			m.PDR10Count++
		}
		rrSum += rr

		facets := c.Facets
		if len(facets) == 0 {
			facets = []string{"unknown"}
		}
		seenF := map[string]bool{}
		for _, f := range facets {
			f = strings.ToLower(strings.TrimSpace(f))
			if f == "" || seenF[f] {
				continue
			}
			seenF[f] = true
			fa := byFacet[f]
			if fa == nil {
				fa = &facetAccum{}
				byFacet[f] = fa
			}
			fa.cases++
			if delivered {
				fa.delivered++
			}
			if pdr5 {
				fa.pdr5++
			}
			if pdr10 {
				fa.pdr10++
			}
			fa.rrSum += rr
		}
	}

	if m.CasesWithTargets > 0 {
		denom := float64(m.CasesWithTargets)
		m.EDR = float64(m.DeliveredCount) / denom
		m.PDR5 = float64(m.PDR5Count) / denom
		m.PDR10 = float64(m.PDR10Count) / denom
		m.MRRDelivery = rrSum / denom
	}
	if m.DynamicTotalLines > 0 {
		m.SNRLines = float64(m.DynamicTargetLines) / float64(m.DynamicTotalLines)
	}
	if len(byFacet) > 0 {
		m.ByFacet = make(map[string]FacetDeliveryMetrics, len(byFacet))
		for f, fa := range byFacet {
			fm := FacetDeliveryMetrics{
				Facet:          f,
				CasesCount:     fa.cases,
				DeliveredCount: fa.delivered,
			}
			if fa.cases > 0 {
				d := float64(fa.cases)
				fm.EDR = float64(fa.delivered) / d
				fm.PDR5 = float64(fa.pdr5) / d
				fm.PDR10 = float64(fa.pdr10) / d
				fm.MRRDelivery = fa.rrSum / d
			}
			m.ByFacet[f] = fm
		}
	}
	return m
}

// --- v0.8 dev-rolling Dataset Builder & 0-Overlap Validator (0-model, read-only) ---

const devRollingSchema = "v08-dev-rolling-v1"

// devRollingExclusionSet holds raw incident IDs, irreversible SHA-256 ID hashes, and irreversible
// SHA-256 normalized situation hashes loaded from external exclusion lists (without ever touching eval-holdout/).
type devRollingExclusionSet struct {
	RawIDs          map[string]bool
	IDHashes        map[string]bool
	SituationHashes map[string]bool
	SourcesLoaded   int
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeHashToken(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "sha256:")
	if len(s) != 64 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return s, true
}

func incidentSituationHash(situation string) string {
	q := norm.Q(situation)
	if q == "" {
		return ""
	}
	return sha256HexString(q)
}

// loadDevRollingExclusions parses one or more external exclusion files in any of these formats:
//   - collabSet JSON (`{"incidents": [...]}`) or JSON array of collabIncident
//   - hash manifest JSON (`{"ids": [...], "id_hashes": [...], "situation_hashes": [...]}`)
//   - JSON string array (`["id1", "sha256:..."]`)
//   - plain text line-delimited IDs or `sha256:<64-hex>` digests (ignoring `#` comments and blank lines)
func loadDevRollingExclusions(paths []string) (*devRollingExclusionSet, error) {
	ex := &devRollingExclusionSet{
		RawIDs:          map[string]bool{},
		IDHashes:        map[string]bool{},
		SituationHashes: map[string]bool{},
	}
	addIDOrHash := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		if h, ok := normalizeHashToken(tok); ok {
			ex.IDHashes[h] = true
			ex.SituationHashes[h] = true
			return
		}
		ex.RawIDs[tok] = true
		ex.IDHashes[sha256HexString(tok)] = true
	}

	for _, rawPath := range paths {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read exclusion file %s: %w", p, err)
		}
		ex.SourcesLoaded++
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "{") {
			var obj struct {
				Incidents       []collabIncident `json:"incidents"`
				IDs             []string         `json:"ids"`
				IDHashes        []string         `json:"id_hashes"`
				SituationHashes []string         `json:"situation_hashes"`
				ContentHashes   []string         `json:"content_hashes"`
			}
			if err := json.Unmarshal(raw, &obj); err != nil {
				return nil, fmt.Errorf("parse JSON exclusion file %s: %w", p, err)
			}
			for _, inc := range obj.Incidents {
				if id := strings.TrimSpace(inc.ID); id != "" {
					ex.RawIDs[id] = true
					ex.IDHashes[sha256HexString(id)] = true
				}
				if sh := incidentSituationHash(inc.Situation); sh != "" {
					ex.SituationHashes[sh] = true
				}
			}
			for _, id := range obj.IDs {
				addIDOrHash(id)
			}
			for _, h := range obj.IDHashes {
				if nh, ok := normalizeHashToken(h); ok {
					ex.IDHashes[nh] = true
				}
			}
			for _, h := range obj.SituationHashes {
				if nh, ok := normalizeHashToken(h); ok {
					ex.SituationHashes[nh] = true
				}
			}
			for _, h := range obj.ContentHashes {
				if nh, ok := normalizeHashToken(h); ok {
					ex.SituationHashes[nh] = true
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			var strArr []string
			if json.Unmarshal(raw, &strArr) == nil {
				for _, s := range strArr {
					addIDOrHash(s)
				}
				continue
			}
			var incs []collabIncident
			if err := json.Unmarshal(raw, &incs); err != nil {
				return nil, fmt.Errorf("parse JSON array exclusion file %s: %w", p, err)
			}
			for _, inc := range incs {
				if id := strings.TrimSpace(inc.ID); id != "" {
					ex.RawIDs[id] = true
					ex.IDHashes[sha256HexString(id)] = true
				}
				if sh := incidentSituationHash(inc.Situation); sh != "" {
					ex.SituationHashes[sh] = true
				}
			}
			continue
		}
		sc := bufio.NewScanner(strings.NewReader(trimmed))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			addIDOrHash(line)
		}
	}
	return ex, nil
}

// DevRollingDisjointReport records zero-overlap and date-boundary audit results for dev-rolling assembly.
type DevRollingDisjointReport struct {
	ExclusionSources      int      `json:"exclusion_sources"`
	ExclusionIDCount      int      `json:"exclusion_id_count"`
	ExclusionHashCount    int      `json:"exclusion_hash_count"`
	OverlapIDs            []string `json:"overlap_ids,omitempty"`
	OverlapIDHashes       []string `json:"overlap_id_hashes,omitempty"`
	OverlapSituationIDs   []string `json:"overlap_situation_ids,omitempty"`
	DateViolationIDs      []string `json:"date_violation_ids,omitempty"`
	DuplicateIDsDropped   int      `json:"duplicate_ids_dropped"`
	DisjointPass          bool     `json:"disjoint_pass"`
	ZeroDateViolationPass bool     `json:"zero_date_violation_pass"`
}

// DevRollingOutput is the structured JSON emitted by `hardeval dev-rolling`.
type DevRollingOutput struct {
	Schema         string                   `json:"schema"`
	DatasetRole    string                   `json:"dataset_role"`
	RoleBanner     string                   `json:"role_banner"`
	AfterDay       string                   `json:"after_day,omitempty"`
	AnchorCount    int                      `json:"anchor_count"`
	RollingCount   int                      `json:"rolling_count"`
	TotalCount     int                      `json:"total_count"`
	PriorCount     int                      `json:"prior_memory_count"`
	MinDay         string                   `json:"min_day,omitempty"`
	MaxDay         string                   `json:"max_day,omitempty"`
	UniqueDays     int                      `json:"unique_days"`
	BySource       map[string]int           `json:"by_source,omitempty"`
	DisjointReport DevRollingDisjointReport `json:"disjoint_report"`
	ManifestSHA256 string                   `json:"manifest_sha256"`
	Incidents      []collabIncident         `json:"incidents"`
}

// DevRollingHashManifest holds irreversible SHA-256 digests of incident IDs and normalized situations
// so downstream disjointness checks never need to read any protected dataset directly.
type DevRollingHashManifest struct {
	Schema          string   `json:"schema"`
	Count           int      `json:"count"`
	IDHashes        []string `json:"id_hashes"`
	SituationHashes []string `json:"situation_hashes"`
}

type devRollingBuildOptions struct {
	AnchorInputs  []string
	RollingInputs []string
	AfterDay      string // if set, every incident in RollingInputs must satisfy day > AfterDay
	ExcludePaths  []string
}

func buildAndVerifyDevRolling(opts devRollingBuildOptions) (DevRollingOutput, error) {
	ex, err := loadDevRollingExclusions(opts.ExcludePaths)
	if err != nil {
		return DevRollingOutput{}, err
	}
	afterDay := heDay(opts.AfterDay)
	if opts.AfterDay != "" && afterDay == "" {
		return DevRollingOutput{}, fmt.Errorf("invalid -after-day %q (want YYYY-MM-DD)", opts.AfterDay)
	}

	out := DevRollingOutput{
		Schema:      devRollingSchema,
		DatasetRole: datasetRoleDevRolling,
		RoleBanner:  datasetRoleBanner(datasetRoleDevRolling),
		AfterDay:    afterDay,
		BySource:    map[string]int{},
		DisjointReport: DevRollingDisjointReport{
			ExclusionSources:   ex.SourcesLoaded,
			ExclusionIDCount:   len(ex.RawIDs),
			ExclusionHashCount: len(ex.IDHashes) + len(ex.SituationHashes),
		},
	}

	seenIDs := map[string]bool{}
	days := map[string]bool{}

	ingest := func(paths []string, isRolling bool) error {
		for _, rawPath := range paths {
			p := strings.TrimSpace(rawPath)
			if p == "" {
				continue
			}
			set, err := readCollabSetFile(p)
			if err != nil {
				return fmt.Errorf("read cases %s: %w", p, err)
			}
			for _, inc := range set.Incidents {
				id := strings.TrimSpace(inc.ID)
				if id == "" {
					continue
				}
				if seenIDs[id] {
					out.DisjointReport.DuplicateIDsDropped++
					continue
				}
				seenIDs[id] = true

				idHash := sha256HexString(id)
				sitHash := incidentSituationHash(inc.Situation)
				if ex.RawIDs[id] {
					out.DisjointReport.OverlapIDs = append(out.DisjointReport.OverlapIDs, id)
				} else if ex.IDHashes[idHash] {
					out.DisjointReport.OverlapIDHashes = append(out.DisjointReport.OverlapIDHashes, id)
				}
				if sitHash != "" && ex.SituationHashes[sitHash] {
					out.DisjointReport.OverlapSituationIDs = append(out.DisjointReport.OverlapSituationIDs, id)
				}
				d := heDay(inc.Day)
				if isRolling && afterDay != "" && (d == "" || d <= afterDay) {
					out.DisjointReport.DateViolationIDs = append(out.DisjointReport.DateViolationIDs, id)
				}

				if isRolling {
					out.RollingCount++
				} else {
					out.AnchorCount++
				}
				if inc.PriorMemory {
					out.PriorCount++
				}
				if d != "" {
					days[d] = true
					if out.MinDay == "" || d < out.MinDay {
						out.MinDay = d
					}
					if d > out.MaxDay {
						out.MaxDay = d
					}
				}
				src := strings.TrimSpace(inc.Source)
				if src == "" {
					src = "unknown"
				}
				out.BySource[src]++
				out.Incidents = append(out.Incidents, inc)
			}
		}
		return nil
	}

	if err := ingest(opts.AnchorInputs, false); err != nil {
		return DevRollingOutput{}, err
	}
	if err := ingest(opts.RollingInputs, true); err != nil {
		return DevRollingOutput{}, err
	}
	if len(out.Incidents) == 0 {
		return DevRollingOutput{}, errors.New("no incidents loaded")
	}

	// Deterministic canonical order: day asc, then ID asc.
	slices.SortStableFunc(out.Incidents, func(a, b collabIncident) int {
		if c := strings.Compare(heDay(a.Day), heDay(b.Day)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	sort.Strings(out.DisjointReport.OverlapIDs)
	sort.Strings(out.DisjointReport.OverlapIDHashes)
	sort.Strings(out.DisjointReport.OverlapSituationIDs)
	sort.Strings(out.DisjointReport.DateViolationIDs)

	out.TotalCount = len(out.Incidents)
	out.UniqueDays = len(days)
	out.DisjointReport.DisjointPass = len(out.DisjointReport.OverlapIDs) == 0 &&
		len(out.DisjointReport.OverlapIDHashes) == 0 &&
		len(out.DisjointReport.OverlapSituationIDs) == 0
	out.DisjointReport.ZeroDateViolationPass = len(out.DisjointReport.DateViolationIDs) == 0

	// Compute deterministic manifest SHA-256 over sorted (day, id, situation_hash).
	mh := sha256.New()
	for _, inc := range out.Incidents {
		fmt.Fprintf(mh, "%s\t%s\t%s\n", heDay(inc.Day), strings.TrimSpace(inc.ID), incidentSituationHash(inc.Situation))
	}
	out.ManifestSHA256 = hex.EncodeToString(mh.Sum(nil))
	return out, nil
}

func buildDevRollingHashManifest(incs []collabIncident) DevRollingHashManifest {
	idSet := map[string]bool{}
	sitSet := map[string]bool{}
	for _, inc := range incs {
		if id := strings.TrimSpace(inc.ID); id != "" {
			idSet[sha256HexString(id)] = true
		}
		if sh := incidentSituationHash(inc.Situation); sh != "" {
			sitSet[sh] = true
		}
	}
	ids := make([]string, 0, len(idSet))
	for h := range idSet {
		ids = append(ids, h)
	}
	sort.Strings(ids)
	sits := make([]string, 0, len(sitSet))
	for h := range sitSet {
		sits = append(sits, h)
	}
	sort.Strings(sits)
	return DevRollingHashManifest{
		Schema:          "v08-dataset-hashes-v1",
		Count:           len(incs),
		IDHashes:        ids,
		SituationHashes: sits,
	}
}

func splitCSVFlag(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// hardevalDevRolling builds and/or verifies a v0.8 dev-rolling dataset with strict zero-overlap
// (raw ID + SHA-256 ID hash + SHA-256 normalized situation hash) and date-boundary checks.
// Strictly read-only and 0 model calls; never reads or hardcodes any protected holdout path.
func hardevalDevRolling(args []string) error {
	fs := flag.NewFlagSet("hardeval dev-rolling", flag.ContinueOnError)
	anchorInputs := fs.String("anchor-inputs", "", "comma-separated pre-existing anchor dev case JSON paths")
	rollingInputs := fs.String("rolling-inputs", "", "comma-separated post-cutoff rolling case JSON paths")
	inputs := fs.String("inputs", "", "alias for -anchor-inputs when verifying or merging general dev case JSON paths")
	afterDay := fs.String("after-day", "", "strict lower bound YYYY-MM-DD for -rolling-inputs (every rolling case must have day > after-day)")
	excludeIDs := fs.String("exclude-ids", "", "comma-separated external exclusion file paths (IDs, SHA-256 hashes, or JSON sets) for 0-overlap enforcement")
	outPath := fs.String("out", "", "optional output path (0600) to write the assembled dev-rolling JSON")
	exportHashesPath := fs.String("export-hashes", "", "optional output path (0600) to write irreversible SHA-256 ID+situation hashes")
	verifyOnly := fs.Bool("verify-only", false, "verify disjointness and date bounds only without writing -out")
	if err := fs.Parse(args); err != nil {
		return err
	}

	anchors := append(splitCSVFlag(*anchorInputs), splitCSVFlag(*inputs)...)
	rolling := splitCSVFlag(*rollingInputs)
	if len(anchors) == 0 && len(rolling) == 0 {
		return errors.New("at least one of -anchor-inputs, -rolling-inputs, or -inputs is required")
	}

	res, err := buildAndVerifyDevRolling(devRollingBuildOptions{
		AnchorInputs:  anchors,
		RollingInputs: rolling,
		AfterDay:      *afterDay,
		ExcludePaths:  splitCSVFlag(*excludeIDs),
	})
	if err != nil {
		return err
	}

	summary := struct {
		Schema         string                   `json:"schema"`
		DatasetRole    string                   `json:"dataset_role"`
		AfterDay       string                   `json:"after_day,omitempty"`
		AnchorCount    int                      `json:"anchor_count"`
		RollingCount   int                      `json:"rolling_count"`
		TotalCount     int                      `json:"total_count"`
		PriorCount     int                      `json:"prior_memory_count"`
		MinDay         string                   `json:"min_day,omitempty"`
		MaxDay         string                   `json:"max_day,omitempty"`
		UniqueDays     int                      `json:"unique_days"`
		BySource       map[string]int           `json:"by_source,omitempty"`
		ManifestSHA256 string                   `json:"manifest_sha256"`
		DisjointReport DevRollingDisjointReport `json:"disjoint_report"`
	}{
		Schema:         res.Schema,
		DatasetRole:    res.DatasetRole,
		AfterDay:       res.AfterDay,
		AnchorCount:    res.AnchorCount,
		RollingCount:   res.RollingCount,
		TotalCount:     res.TotalCount,
		PriorCount:     res.PriorCount,
		MinDay:         res.MinDay,
		MaxDay:         res.MaxDay,
		UniqueDays:     res.UniqueDays,
		BySource:       res.BySource,
		ManifestSHA256: res.ManifestSHA256,
		DisjointReport: res.DisjointReport,
	}
	rawSum, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(rawSum))

	if !res.DisjointReport.DisjointPass {
		return fmt.Errorf("dev-rolling overlap detected: ids=%d id_hashes=%d situations=%d",
			len(res.DisjointReport.OverlapIDs), len(res.DisjointReport.OverlapIDHashes), len(res.DisjointReport.OverlapSituationIDs))
	}
	if !res.DisjointReport.ZeroDateViolationPass {
		return fmt.Errorf("dev-rolling date-boundary violation: %d rolling case(s) on or before %s",
			len(res.DisjointReport.DateViolationIDs), res.AfterDay)
	}

	if p := strings.TrimSpace(*exportHashesPath); p != "" {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		hm := buildDevRollingHashManifest(res.Incidents)
		b, err := json.MarshalIndent(hm, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return fmt.Errorf("write -export-hashes: %w", err)
		}
	}
	if !*verifyOnly {
		if p := strings.TrimSpace(*outPath); p != "" {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return err
			}
			b, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				return err
			}
			if err := os.WriteFile(p, b, 0o600); err != nil {
				return fmt.Errorf("write -out: %w", err)
			}
		}
	}
	return nil
}
