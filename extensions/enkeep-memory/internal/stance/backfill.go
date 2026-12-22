package stance

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

// DefaultBackfillDays is the default rolling window for stance-backfill when
// neither --days nor --refs is provided.
const DefaultBackfillDays = 30

// BackfillOptions configures RunBackfill.
type BackfillOptions struct {
	Days           int
	Refs           []string
	DryRun         bool
	Force          bool // when true, re-extracts even already processed refs
	MaxConcurrency int
	MaxRPM         int
	MemoryYieldMiB int64
	MemorySampler  history.MemorySampler
	YieldFunc      func() bool
	Now            history.ClockFunc
	Sleep          history.SleepFunc
	Route          *model.Route
	Logf           func(string, ...any)
}

// BackfillReport extends BatchReport with persisted store totals and run mode.
type BackfillReport struct {
	BatchReport
	DryRun            bool     `json:"dry_run"`
	Days              int      `json:"days,omitempty"`
	FilteredRefs      []string `json:"filtered_refs,omitempty"`
	RecordsTotal      int      `json:"records_total"`
	ActiveTotal       int      `json:"active_total"`
	TentativeTotal    int      `json:"tentative_total"`
	SupersededTotal   int      `json:"superseded_total"`
	ProcessedRefsSize int      `json:"processed_refs_size"`
}

// RunBackfill filters units by Refs or Days, runs rate-limited and memory-guarded
// non-GPT stance extraction, and atomically persists <dir>/stances-state.json
// unless DryRun is true.
func RunBackfill(ctx context.Context, dir string, units []Unit, m model.Model, opts BackfillOptions) (BackfillReport, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	rt := opts.Route
	if rt == nil {
		rt = DefaultNoGPTRoute()
	}
	cleanRoute, err := SanitizeNoGPTRoute(rt)
	if err != nil {
		return BackfillReport{}, err
	}

	filtered := FilterUnitsForBackfill(units, opts.Days, opts.Refs, nowFn())
	gate := history.NewModelGate(opts.MaxConcurrency, opts.MaxRPM, nowFn, opts.Sleep)
	var yieldMiB int64
	if opts.MemoryYieldMiB > 0 {
		yieldMiB = opts.MemoryYieldMiB
		if yieldMiB < memguard.YieldMinMiB {
			yieldMiB = memguard.YieldMinMiB
		}
		if cgCeil := memguard.CgroupYieldCeiling(memguard.YieldProfileStance); cgCeil > 0 && yieldMiB > cgCeil {
			yieldMiB = cgCeil
		}
	} else {
		yieldMiB = memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)
	}
	memGuard := history.NewMemoryGuard(yieldMiB, opts.MemorySampler)

	// Run model calls outside stances-state.lock, then acquire the cross-process
	// lock solely to reload, merge, and atomically persist updated state.
	batchRep, st, err := ApplyUnitsLocked(ctx, dir, m, cleanRoute, filtered, RunOptions{
		SkipProcessed: !opts.Force,
		DryRun:        opts.DryRun,
		Gate:          gate,
		MemoryGuard:   memGuard,
		YieldFunc:     opts.YieldFunc,
		Logf:          opts.Logf,
	})
	if st == nil {
		st, _ = Load(dir)
	}

	summary := Summarize(st)
	processedSize := 0
	if st != nil {
		processedSize = len(st.ProcessedRefs)
	}
	rep := BackfillReport{
		BatchReport:       batchRep,
		DryRun:            opts.DryRun,
		Days:              opts.Days,
		FilteredRefs:      opts.Refs,
		RecordsTotal:      summary.Total,
		ActiveTotal:       summary.ByStatus[StatusActive],
		TentativeTotal:    summary.ByStatus[StatusTentativeUnverified],
		SupersededTotal:   summary.ByStatus[StatusSuperseded],
		ProcessedRefsSize: processedSize,
	}
	return rep, err
}

// FilterUnitsForBackfill filters units by explicit ref list or trailing day window.
// When refs is non-empty, only units matching one of refs (exact match or suffix)
// are returned. Otherwise, if days > 0, units with Day >= cutoff (UTC) are kept.
func FilterUnitsForBackfill(units []Unit, days int, refs []string, now time.Time) []Unit {
	if len(units) == 0 {
		return nil
	}
	var wantRefs []string
	for _, r := range refs {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			wantRefs = append(wantRefs, trimmed)
		}
	}
	var cutoffDay string
	if len(wantRefs) == 0 && days > 0 {
		cutoffDay = now.UTC().AddDate(0, 0, -days).Format("2006-01-02")
	}

	out := make([]Unit, 0, len(units))
	for _, u := range units {
		if len(wantRefs) > 0 {
			matched := false
			for _, w := range wantRefs {
				if u.Ref == w || strings.HasSuffix(u.Ref, "/"+w) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		} else if cutoffDay != "" && len(u.Day) >= 10 {
			if u.Day[:10] < cutoffDay {
				continue
			}
		}
		out = append(out, u)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].Ref < out[j].Ref
	})
	return out
}

// StatusSummary reports aggregate counts for stance-status.
type StatusSummary struct {
	Version           int            `json:"version"`
	UpdatedAt         string         `json:"updated_at,omitempty"`
	Total             int            `json:"total"`
	Exportable        int            `json:"exportable"`
	VerifiedSelf      int            `json:"verified_self"`
	Unverified        int            `json:"unverified"`
	StaleOnly         int            `json:"stale_only"`
	ProcessedRefsSize int            `json:"processed_refs_size"`
	ByLayer           map[string]int `json:"by_layer"`
	ByDomain          map[string]int `json:"by_domain"`
	ByStatus          map[string]int `json:"by_status"`
	ByConfidence      map[string]int `json:"by_confidence"`
	LastRun           *RunSummary    `json:"last_run,omitempty"`
}

// Summarize computes deterministic aggregate metrics for st.
func Summarize(st *State) StatusSummary {
	s := StatusSummary{
		ByLayer:      make(map[string]int),
		ByDomain:     make(map[string]int),
		ByStatus:     make(map[string]int),
		ByConfidence: make(map[string]int),
	}
	if st == nil {
		return s
	}
	s.Version = st.Version
	s.UpdatedAt = st.UpdatedAt
	s.ProcessedRefsSize = len(st.ProcessedRefs)
	s.Exportable = len(st.ActiveRecords())
	if st.LastRun != nil {
		cp := *st.LastRun
		s.LastRun = &cp
	}

	for _, r := range st.SortedRecords() {
		s.Total++
		s.ByLayer[r.Layer]++
		s.ByDomain[r.Domain]++
		s.ByStatus[r.Status]++
		s.ByConfidence[r.Confidence]++
		if r.HasVerifiedSelfSource() {
			s.VerifiedSelf++
		} else {
			s.Unverified++
		}
		if r.IsStaleOnly() {
			s.StaleOnly++
		}
	}
	return s
}

// AuditFinding identifies one invariant violation or suspicious record found by Audit.
type AuditFinding struct {
	RecordID string `json:"record_id"`
	Severity string `json:"severity"` // "error" | "warn"
	Code     string `json:"code"`
	Detail   string `json:"detail"`
}

// AuditReport is returned by Audit and emitted by stance-audit.
type AuditReport struct {
	Summary  StatusSummary  `json:"summary"`
	OK       bool           `json:"ok"`
	Findings []AuditFinding `json:"findings,omitempty"`
}

// Audit validates all records in st against the anti-mixing, speaker
// verifiability, and supersedes-chain invariants.
func Audit(st *State) AuditReport {
	rep := AuditReport{
		Summary: Summarize(st),
		OK:      true,
	}
	if st == nil {
		return rep
	}
	for _, r := range st.SortedRecords() {
		if IsAIOperationRule(r.Topic, r.StanceSummary, r.ReasoningPrinciple, r.Counterexample) {
			rep.OK = false
			rep.Findings = append(rep.Findings, AuditFinding{
				RecordID: r.ID,
				Severity: "error",
				Code:     "ai_operation_rule_leak",
				Detail:   fmt.Sprintf("record %s matches AI/assistant operation rule gate", r.ID),
			})
		}
		if !r.HasVerifiedSelfSource() && r.Status == StatusActive {
			rep.OK = false
			rep.Findings = append(rep.Findings, AuditFinding{
				RecordID: r.ID,
				Severity: "error",
				Code:     "unverified_marked_active",
				Detail:   "record without verified_self source must be tentative_unverified, not active",
			})
		}
		if len(r.SourceRefs) == 0 {
			rep.OK = false
			rep.Findings = append(rep.Findings, AuditFinding{
				RecordID: r.ID,
				Severity: "error",
				Code:     "missing_source_refs",
				Detail:   "record has no verifiable source citation",
			})
		}
		if r.Supersedes != "" {
			if r.Supersedes == r.ID {
				rep.OK = false
				rep.Findings = append(rep.Findings, AuditFinding{
					RecordID: r.ID,
					Severity: "error",
					Code:     "self_supersedes",
					Detail:   "record supersedes itself",
				})
			} else if _, ok := st.Records[r.Supersedes]; !ok {
				rep.OK = false
				rep.Findings = append(rep.Findings, AuditFinding{
					RecordID: r.ID,
					Severity: "error",
					Code:     "dangling_supersedes",
					Detail:   fmt.Sprintf("supersedes target %s does not exist", r.Supersedes),
				})
			} else if st.wouldCreateSupersedesCycle(r.ID, r.Supersedes) {
				rep.OK = false
				rep.Findings = append(rep.Findings, AuditFinding{
					RecordID: r.ID,
					Severity: "error",
					Code:     "supersedes_cycle",
					Detail:   fmt.Sprintf("supersedes chain starting at %s contains a cycle", r.ID),
				})
			}
		}
		if r.IsStaleOnly() && (r.Status == StatusActive || r.Status == StatusTentativeUnverified) {
			rep.Findings = append(rep.Findings, AuditFinding{
				RecordID: r.ID,
				Severity: "warn",
				Code:     "stale_only_sources",
				Detail:   "all source citations come from stale KB body snapshots",
			})
		}
	}
	return rep
}
