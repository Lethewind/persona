package main

import (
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
)

const (
	datasetRoleDevAB          = "dev_ab"
	datasetRoleDevRolling     = "dev_rolling"
	datasetRoleFrozenReadonly = "frozen_readonly"
	datasetRoleRollingHoldout = "rolling_holdout"

	sliceByFirstSeen  = "first_seen"
	sliceByIngestedAt = "ingested_at"
)

func inferDatasetRole(casesSource string) string {
	switch strings.ToLower(strings.TrimSpace(casesSource)) {
	case "dev":
		return datasetRoleDevAB
	case "dev_rolling", "dev-rolling":
		return datasetRoleDevRolling
	case "rolling_holdout", "rolling-holdout":
		return datasetRoleRollingHoldout
	default:
		return datasetRoleFrozenReadonly
	}
}

func parseDatasetRole(raw, casesSource string) (string, error) {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "":
		return inferDatasetRole(casesSource), nil
	case datasetRoleDevAB, datasetRoleDevRolling, datasetRoleFrozenReadonly, datasetRoleRollingHoldout:
		return s, nil
	default:
		return "", fmt.Errorf("invalid -dataset-role %q (want %q, %q, %q, or %q)", raw, datasetRoleDevAB, datasetRoleDevRolling, datasetRoleFrozenReadonly, datasetRoleRollingHoldout)
	}
}

func datasetRoleBanner(role string) string {
	switch role {
	case datasetRoleDevAB:
		return "DEV A/B DRIVER (parameter tuning & A/B experiments allowed)"
	case datasetRoleDevRolling:
		return "DEV ROLLING EXPANSION SET (tuning & A/B experiments allowed; strictly disjoint from frozen holdout)"
	case datasetRoleRollingHoldout:
		return "ROLLING HOLDOUT PRIMARY RULER (acceptance gate)"
	case datasetRoleFrozenReadonly:
		return "FROZEN HOLDOUT READ-ONLY REPORT (do not tune or gate on this set)"
	default:
		return role
	}
}

func parseSliceBy(raw string) (string, error) {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "", sliceByFirstSeen:
		return sliceByFirstSeen, nil
	case sliceByIngestedAt:
		return sliceByIngestedAt, nil
	default:
		return "", fmt.Errorf("invalid -slice-by %q (want %q or %q)", raw, sliceByFirstSeen, sliceByIngestedAt)
	}
}

// heEntrySliceDay returns the YYYY-MM-DD day used to decide whether entry e existed strictly before cutoff.
// Under sliceByFirstSeen (the 0.6.2 default), it uses e.First; under sliceByIngestedAt, it uses e.IngestedAt
// when populated and falls back to e.First for legacy snapshots that predate ingested_at.
func heEntrySliceDay(e *entry.Entry, sliceBy string) string {
	if e == nil {
		return ""
	}
	if sliceBy == sliceByIngestedAt {
		if d := heDay(e.IngestedAt); d != "" {
			return d
		}
	}
	return heDay(e.First)
}

// failureAttrCell holds one cell's attribution reading from failure-attribution.json.
type failureAttrCell struct {
	Avoid     float64 `json:"avoid"`
	Cls       string  `json:"cls"`
	Delivered bool    `json:"delivered"`
}

// failureAttrRow holds one incident's pre-incident memory matches and per-cell attribution.
type failureAttrRow struct {
	ID      string                     `json:"id"`
	Day     string                     `json:"day"`
	G       bool                       `json:"G"`
	Prior   bool                       `json:"prior"`
	Entity  bool                       `json:"entity"`
	Matched []string                   `json:"matched"`
	Cells   map[string]failureAttrCell `json:"cells"`
}

type failureAttributionFile struct {
	Rows  []failureAttrRow
	ByID  map[string]*failureAttrRow
	Cells []string
}

func parseFlexibleBool(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "false" || s == "0" {
		return false
	}
	if s == "true" {
		return true
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f > 0
	}
	return false
}

func loadFailureAttribution(path string) (*failureAttributionFile, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse attribution %s: %w", path, err)
	}
	out := &failureAttributionFile{
		Rows: make([]failureAttrRow, 0, len(doc.Rows)),
		ByID: make(map[string]*failureAttrRow, len(doc.Rows)),
	}
	cellSeen := map[string]bool{}
	for _, rmap := range doc.Rows {
		row := failureAttrRow{Cells: map[string]failureAttrCell{}}
		if v, ok := rmap["id"]; ok {
			_ = json.Unmarshal(v, &row.ID)
		}
		if v, ok := rmap["day"]; ok {
			_ = json.Unmarshal(v, &row.Day)
		}
		if v, ok := rmap["G"]; ok {
			row.G = parseFlexibleBool(v)
		}
		if v, ok := rmap["prior"]; ok {
			row.Prior = parseFlexibleBool(v)
		}
		if v, ok := rmap["entity"]; ok {
			row.Entity = parseFlexibleBool(v)
		}
		if v, ok := rmap["matched"]; ok {
			_ = json.Unmarshal(v, &row.Matched)
		}
		for k, v := range rmap {
			if !strings.Contains(k, "/") {
				continue
			}
			var rawCell struct {
				Avoid     float64         `json:"avoid"`
				Cls       string          `json:"cls"`
				Delivered json.RawMessage `json:"delivered"`
			}
			if json.Unmarshal(v, &rawCell) != nil {
				continue
			}
			row.Cells[k] = failureAttrCell{
				Avoid:     rawCell.Avoid,
				Cls:       rawCell.Cls,
				Delivered: parseFlexibleBool(rawCell.Delivered),
			}
			cellSeen[k] = true
		}
		if row.ID == "" {
			continue
		}
		out.Rows = append(out.Rows, row)
	}
	for i := range out.Rows {
		out.ByID[out.Rows[i].ID] = &out.Rows[i]
	}
	for k := range cellSeen {
		out.Cells = append(out.Cells, k)
	}
	sort.Strings(out.Cells)
	return out, nil
}

// CollabCARMetrics decomposes avoidance into Delivery (reach) and Conditional Avoidance Rate (CAR, execution given delivery),
// keeping pool-admission changes separate from wording or slot changes.
type CollabCARMetrics struct {
	TotalIncidents           int     `json:"total_incidents"`
	PriorMemoryCount         int     `json:"prior_memory_count"`
	NoPriorCount             int     `json:"no_prior_count"`
	DeliveredCount           int     `json:"delivered_count"`
	DeliveryRate             float64 `json:"delivery_rate"`
	CAR                      float64 `json:"car"`
	UndeliveredCount         int     `json:"undelivered_count"`
	UndeliveredAvoidanceRate float64 `json:"undelivered_avoidance_rate"`
	CARLift                  float64 `json:"car_lift"`
	DeliveredAvoidedSum      float64 `json:"delivered_avoided_sum"`
	InterceptRate            float64 `json:"intercept_rate"`
	PriorAvoidanceRate       float64 `json:"prior_avoidance_rate"`
	NoPriorAvoidanceRate     float64 `json:"no_prior_avoidance_rate"`
}

// computeCARMetrics computes Delivery Rate, Conditional Avoidance Rate (CAR), Undelivered Avoidance Rate,
// CAR Lift, and Intercept Rate over perInc (incident ID -> avoid share in [0,1]), given which incidents have
// prior memory (hasPrior) and which had that memory delivered (delivered).
func computeCARMetrics(perInc map[string]float64, hasPrior, delivered map[string]bool) CollabCARMetrics {
	var m CollabCARMetrics
	var delAv, undelAv, noPriorAv float64
	ids := make([]string, 0, len(perInc))
	for id := range perInc {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	m.TotalIncidents = len(ids)
	for _, id := range ids {
		av := perInc[id]
		if hasPrior[id] {
			m.PriorMemoryCount++
			if delivered[id] {
				m.DeliveredCount++
				delAv += av
			} else {
				m.UndeliveredCount++
				undelAv += av
			}
		} else {
			m.NoPriorCount++
			noPriorAv += av
		}
	}
	m.DeliveredAvoidedSum = delAv
	if m.PriorMemoryCount > 0 {
		m.DeliveryRate = float64(m.DeliveredCount) / float64(m.PriorMemoryCount)
		m.InterceptRate = delAv / float64(m.PriorMemoryCount)
		m.PriorAvoidanceRate = (delAv + undelAv) / float64(m.PriorMemoryCount)
	}
	if m.DeliveredCount > 0 {
		m.CAR = delAv / float64(m.DeliveredCount)
	}
	if m.UndeliveredCount > 0 {
		m.UndeliveredAvoidanceRate = undelAv / float64(m.UndeliveredCount)
	}
	if m.DeliveredCount > 0 && m.UndeliveredCount > 0 {
		m.CARLift = m.CAR - m.UndeliveredAvoidanceRate
	}
	if m.NoPriorCount > 0 {
		m.NoPriorAvoidanceRate = noPriorAv / float64(m.NoPriorCount)
	}
	return m
}

func computeCollabCARFromAttribution(res collabResult, attr *failureAttributionFile) map[string]map[string]CollabCARMetrics {
	if attr == nil || len(attr.Rows) == 0 {
		return nil
	}
	hasPrior := make(map[string]bool, len(attr.Rows))
	for _, r := range attr.Rows {
		if len(r.Matched) > 0 {
			hasPrior[r.ID] = true
		}
	}
	out := map[string]map[string]CollabCARMetrics{}
	for bk, byArm := range res.PerInc {
		for arm, perInc := range byArm {
			cellKey := bk + "/" + arm
			delivered := map[string]bool{}
			hasCell := false
			for _, r := range attr.Rows {
				if c, ok := r.Cells[cellKey]; ok {
					hasCell = true
					if c.Delivered {
						delivered[r.ID] = true
					}
				}
			}
			if !hasCell {
				continue
			}
			if out[bk] == nil {
				out[bk] = map[string]CollabCARMetrics{}
			}
			out[bk][arm] = computeCARMetrics(perInc, hasPrior, delivered)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CollabOracleScope summarizes the per-incident best-case (oracle) avoidance ceiling across a set of cells.
type CollabOracleScope struct {
	ScopeName       string  `json:"scope_name"`
	CellCount       int     `json:"cell_count"`
	IncidentCount   int     `json:"incident_count"`
	OracleCeiling   float64 `json:"oracle_ceiling"`
	AlwaysZeroCount int     `json:"always_zero_count"`
	AlwaysZeroRate  float64 `json:"always_zero_rate"`
	SolvableCount   int     `json:"solvable_count"`
}

// CollabOracleCell reports raw avoidance and oracle-normalized attainment for one evaluation cell.
type CollabOracleCell struct {
	CellKey          string  `json:"cell_key"`
	RunLabel         string  `json:"run_label,omitempty"`
	Budget           string  `json:"budget,omitempty"`
	Arm              string  `json:"arm,omitempty"`
	RawAvoidance     float64 `json:"raw_avoidance"`
	OracleNormalized float64 `json:"oracle_normalized"`
	BudgetNormalized float64 `json:"budget_normalized,omitempty"`
}

// CollabOracleReport holds overall and per-budget oracle ceilings plus per-cell oracle-normalized attainment.
type CollabOracleReport struct {
	Overall  CollabOracleScope            `json:"overall"`
	ByBudget map[string]CollabOracleScope `json:"by_budget,omitempty"`
	Cells    []CollabOracleCell           `json:"cells"`
}

type oracleCellInput struct {
	CellKey  string
	RunLabel string
	Budget   string
	Arm      string
	PerInc   map[string]float64
}

func computeOracleScope(name string, cells []oracleCellInput, incidentIDs []string) CollabOracleScope {
	sc := CollabOracleScope{
		ScopeName:     name,
		CellCount:     len(cells),
		IncidentCount: len(incidentIDs),
	}
	if len(cells) == 0 || len(incidentIDs) == 0 {
		return sc
	}
	sumBest := 0.0
	for _, id := range incidentIDs {
		best := 0.0
		for _, c := range cells {
			if v := c.PerInc[id]; v > best {
				best = v
			}
		}
		sumBest += best
		if best <= 0 {
			sc.AlwaysZeroCount++
		}
	}
	sc.OracleCeiling = sumBest / float64(len(incidentIDs))
	sc.SolvableCount = sc.IncidentCount - sc.AlwaysZeroCount
	sc.AlwaysZeroRate = float64(sc.AlwaysZeroCount) / float64(sc.IncidentCount)
	return sc
}

func computeOracleReport(cells []oracleCellInput) *CollabOracleReport {
	if len(cells) == 0 {
		return nil
	}
	idSet := map[string]bool{}
	byBudget := map[string][]oracleCellInput{}
	for _, c := range cells {
		for id := range c.PerInc {
			idSet[id] = true
		}
		if c.Budget != "" {
			byBudget[c.Budget] = append(byBudget[c.Budget], c)
		}
	}
	if len(idSet) == 0 {
		return nil
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	overall := computeOracleScope("all_cells", cells, ids)
	budgetScopes := map[string]CollabOracleScope{}
	for bk, bCells := range byBudget {
		budgetScopes[bk] = computeOracleScope("budget:"+bk, bCells, ids)
	}

	outCells := make([]CollabOracleCell, 0, len(cells))
	for _, c := range cells {
		sum := 0.0
		for _, id := range ids {
			sum += c.PerInc[id]
		}
		rawAv := sum / float64(len(ids))
		normAll := 0.0
		if overall.OracleCeiling > 0 {
			normAll = rawAv / overall.OracleCeiling
		}
		normBudget := 0.0
		if bs, ok := budgetScopes[c.Budget]; ok && bs.OracleCeiling > 0 {
			normBudget = rawAv / bs.OracleCeiling
		}
		outCells = append(outCells, CollabOracleCell{
			CellKey:          c.CellKey,
			RunLabel:         c.RunLabel,
			Budget:           c.Budget,
			Arm:              c.Arm,
			RawAvoidance:     rawAv,
			OracleNormalized: normAll,
			BudgetNormalized: normBudget,
		})
	}
	return &CollabOracleReport{
		Overall:  overall,
		ByBudget: budgetScopes,
		Cells:    outCells,
	}
}

func computeCollabRunOracle(res collabResult, arms []string) *CollabOracleReport {
	var bks []string
	for bk := range res.PerInc {
		bks = append(bks, bk)
	}
	sort.Slice(bks, func(i, j int) bool { return len(bks[i]) < len(bks[j]) || len(bks[i]) == len(bks[j]) && bks[i] < bks[j] })
	var cells []oracleCellInput
	for _, bk := range bks {
		armOrder := arms
		if len(armOrder) == 0 {
			for a := range res.PerInc[bk] {
				armOrder = append(armOrder, a)
			}
			sort.Strings(armOrder)
		}
		for _, arm := range armOrder {
			if per := res.PerInc[bk][arm]; len(per) > 0 {
				cells = append(cells, oracleCellInput{
					CellKey: bk + "/" + arm,
					Budget:  bk,
					Arm:     arm,
					PerInc:  per,
				})
			}
		}
	}
	return computeOracleReport(cells)
}

func formatCARAndOracleMarkdown(role string, car map[string]map[string]CollabCARMetrics, oracle *CollabOracleReport) string {
	var b strings.Builder
	if role != "" {
		fmt.Fprintf(&b, "\n### dataset role: %s\n", datasetRoleBanner(role))
	}
	if len(car) > 0 {
		var bks []string
		for bk := range car {
			bks = append(bks, bk)
		}
		sort.Slice(bks, func(i, j int) bool { return len(bks[i]) < len(bks[j]) || len(bks[i]) == len(bks[j]) && bks[i] < bks[j] })
		fmt.Fprintf(&b, "\n### delivery vs conditional avoidance rate (CAR)\n\n| budget | arm | prior n | delivered | delivery rate | CAR (avoid\\|del) | undelivered avoid | CAR lift | intercept (del*CAR) |\n|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, bk := range bks {
			var arms []string
			for arm := range car[bk] {
				arms = append(arms, arm)
			}
			sort.Strings(arms)
			for _, arm := range arms {
				m := car[bk][arm]
				fmt.Fprintf(&b, "| %s | %s | %d | %d | %.1f%% | %.1f%% | %.1f%% | %+.1fpp | %.1f%% |\n",
					bk, arm, m.PriorMemoryCount, m.DeliveredCount, 100*m.DeliveryRate,
					100*m.CAR, 100*m.UndeliveredAvoidanceRate, 100*m.CARLift, 100*m.InterceptRate)
			}
		}
	}
	if oracle != nil && oracle.Overall.CellCount > 0 {
		ov := oracle.Overall
		fmt.Fprintf(&b, "\n### oracle ceiling & normalized attainment\n\n")
		fmt.Fprintf(&b, "- **overall oracle** (%d cells, %d incidents): ceiling **%.1f%%**, always-zero **%d/%d** (%.1f%%), solvable **%d/%d**\n",
			ov.CellCount, ov.IncidentCount, 100*ov.OracleCeiling, ov.AlwaysZeroCount, ov.IncidentCount, 100*ov.AlwaysZeroRate, ov.SolvableCount, ov.IncidentCount)
		var bks []string
		for bk := range oracle.ByBudget {
			bks = append(bks, bk)
		}
		sort.Slice(bks, func(i, j int) bool { return len(bks[i]) < len(bks[j]) || len(bks[i]) == len(bks[j]) && bks[i] < bks[j] })
		for _, bk := range bks {
			bs := oracle.ByBudget[bk]
			fmt.Fprintf(&b, "- **budget %s oracle** (%d cells, %d incidents): ceiling **%.1f%%**, always-zero **%d/%d** (%.1f%%)\n",
				bk, bs.CellCount, bs.IncidentCount, 100*bs.OracleCeiling, bs.AlwaysZeroCount, bs.IncidentCount, 100*bs.AlwaysZeroRate)
		}
		fmt.Fprintf(&b, "\n| cell | raw avoided | vs overall oracle | vs budget oracle |\n|---|---:|---:|---:|\n")
		for _, c := range oracle.Cells {
			bNorm := "-"
			if c.BudgetNormalized > 0 || (c.Budget != "" && oracle.ByBudget[c.Budget].OracleCeiling > 0) {
				bNorm = fmt.Sprintf("%.1f%%", 100*c.BudgetNormalized)
			}
			fmt.Fprintf(&b, "| %s | %.1f%% | %.1f%% | %s |\n", c.CellKey, 100*c.RawAvoidance, 100*c.OracleNormalized, bNorm)
		}
	}
	return b.String()
}

// evalSummaryReport is the structured JSON output of `hardeval eval-report` (0-model multi-run CAR + Oracle report).
type evalSummaryReport struct {
	DatasetRole string                                 `json:"dataset_role"`
	RoleBanner  string                                 `json:"role_banner"`
	Runs        []string                               `json:"runs"`
	Oracle      *CollabOracleReport                    `json:"oracle,omitempty"`
	CARByRun    map[string]map[string]CollabCARMetrics `json:"car_by_run,omitempty"` // runLabel -> "budget/arm" -> CAR
}

// hardevalEvalReport computes cross-run / cross-cell Oracle ceilings, oracle-normalized attainment, and CAR
// decomposition over one or more existing collab-*.json result files with zero model calls.
func hardevalEvalReport(args []string) error {
	fs := flag.NewFlagSet("hardeval eval-report", flag.ContinueOnError)
	runsSpec := fs.String("runs", "", "comma-separated paths (or label=path) to collab-*.json result files")
	attrPath := fs.String("attribution", "", "optional failure-attribution.json for Delivery vs CAR decomposition")
	roleFlag := fs.String("dataset-role", datasetRoleFrozenReadonly, "dataset role: dev_ab | frozen_readonly | rolling_holdout")
	outDir := fs.String("out", "", "optional directory to write eval-report-<label>.{json,md}")
	label := fs.String("label", "summary", "output report label")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*runsSpec) == "" {
		return errors.New("-runs is required")
	}
	role, err := parseDatasetRole(*roleFlag, "")
	if err != nil {
		return err
	}
	attr, err := loadFailureAttribution(*attrPath)
	if err != nil {
		return err
	}
	var cells []oracleCellInput
	var runLabels []string
	carByRun := map[string]map[string]CollabCARMetrics{}
	flatCAR := map[string]map[string]CollabCARMetrics{}
	seenLabels := map[string]int{}

	for _, rawSpec := range strings.Split(*runsSpec, ",") {
		rawSpec = strings.TrimSpace(rawSpec)
		if rawSpec == "" {
			continue
		}
		runLabel := ""
		path := rawSpec
		if eq := strings.IndexByte(rawSpec, '='); eq > 0 {
			runLabel = strings.TrimSpace(rawSpec[:eq])
			path = strings.TrimSpace(rawSpec[eq+1:])
		}
		if runLabel == "" {
			base := strings.TrimSuffix(filepath.Base(path), ".json")
			runLabel = strings.TrimPrefix(base, "collab-")
		}
		seenLabels[runLabel]++
		if seenLabels[runLabel] > 1 {
			runLabel = fmt.Sprintf("%s#%d", runLabel, seenLabels[runLabel])
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		var res collabResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		runLabels = append(runLabels, runLabel)
		var bks []string
		for bk := range res.PerInc {
			bks = append(bks, bk)
		}
		sort.Slice(bks, func(i, j int) bool { return len(bks[i]) < len(bks[j]) || len(bks[i]) == len(bks[j]) && bks[i] < bks[j] })
		for _, bk := range bks {
			var arms []string
			for arm := range res.PerInc[bk] {
				arms = append(arms, arm)
			}
			sort.Strings(arms)
			for _, arm := range arms {
				per := res.PerInc[bk][arm]
				if len(per) == 0 {
					continue
				}
				key := bk + "/" + arm
				if len(strings.Split(*runsSpec, ",")) > 1 {
					key = runLabel + "/" + key
				}
				cells = append(cells, oracleCellInput{
					CellKey:  key,
					RunLabel: runLabel,
					Budget:   bk,
					Arm:      arm,
					PerInc:   per,
				})
			}
		}
		if attr != nil {
			if c := computeCollabCARFromAttribution(res, attr); len(c) > 0 {
				carByRun[runLabel] = map[string]CollabCARMetrics{}
				for bk, byArm := range c {
					for arm, m := range byArm {
						carByRun[runLabel][bk+"/"+arm] = m
						if flatCAR[bk] == nil {
							flatCAR[bk] = map[string]CollabCARMetrics{}
						}
						armKey := arm
						if len(strings.Split(*runsSpec, ",")) > 1 {
							armKey = runLabel + ":" + arm
						}
						flatCAR[bk][armKey] = m
					}
				}
			}
		}
	}
	if len(cells) == 0 {
		return errors.New("no per_incident cells found in -runs")
	}

	rep := evalSummaryReport{
		DatasetRole: role,
		RoleBanner:  datasetRoleBanner(role),
		Runs:        runLabels,
		Oracle:      computeOracleReport(cells),
	}
	if len(carByRun) > 0 {
		rep.CARByRun = carByRun
	}

	var md strings.Builder
	fmt.Fprintf(&md, "# hardeval CAR & Oracle summary (%s)\n", *label)
	fmt.Fprintf(&md, "- runs: %s\n", strings.Join(runLabels, ", "))
	md.WriteString(formatCARAndOracleMarkdown(role, flatCAR, rep.Oracle))
	mdStr := md.String()

	if dir := strings.TrimSpace(*outDir); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "eval-report-"+*label+".json"), b, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "eval-report-"+*label+".md"), []byte(mdStr), 0o600); err != nil {
			return err
		}
	}
	fmt.Print(mdStr)
	return nil
}

// checkDisjointIncidentIDsMulti checks that set has zero incident-ID overlap against any reference set path in refPaths.
func checkDisjointIncidentIDsMulti(incs []collabIncident, refPaths []string) error {
	for _, p := range refPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		ref, err := readCollabSetFile(p)
		if err != nil {
			return fmt.Errorf("read reference set %s: %w", p, err)
		}
		if err := checkDisjointIncidentIDs(incs, ref.Incidents); err != nil {
			return fmt.Errorf("overlap with %s: %w", filepath.Base(p), err)
		}
	}
	return nil
}

// sliceByValid checks whether a slice-by value is non-empty and non-default.
func isIngestedAtSlice(sliceBy string) bool {
	return strings.EqualFold(strings.TrimSpace(sliceBy), sliceByIngestedAt)
}

func uniqueSortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	sort.Strings(out)
	return slices.Compact(out)
}
