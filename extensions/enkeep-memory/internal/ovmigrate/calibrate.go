package ovmigrate

import (
	"math"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// CalibrationRow is one (rule, class) pair of the truth table, by anonymous labels only.
type CalibrationRow struct {
	Rule    string  `json:"rule"`
	Class   string  `json:"class"`
	Jaccard float64 `json:"jaccard"`
	Overlap float64 `json:"overlap"`
	Label   bool    `json:"label"`
}

// ThresholdScore is the confusion of one threshold pair on the truth table.
type ThresholdScore struct {
	Thresholds ledger.ClassThresholds `json:"thresholds"`
	TP         int                    `json:"tp"`
	FP         int                    `json:"fp"`
	FN         int                    `json:"fn"`
	TN         int                    `json:"tn"`
	Precision  float64                `json:"precision"`
	Recall     float64                `json:"recall"`
	F1         float64                `json:"f1"`
}

// CalibrationReport is the read-only calibration of the class/rule thresholds on a ledger's own abstract-bound rules.
type CalibrationReport struct {
	Rules        int            `json:"rules"`
	Pairs        int            `json:"pairs"`
	Positives    int            `json:"positives"`
	Labeling     string         `json:"labeling"`
	Default      ThresholdScore `json:"default"`
	Best         ThresholdScore `json:"best"`
	GridSize     int            `json:"grid_size"`
	Insufficient bool           `json:"insufficient,omitempty"` // no positive or no negative label: keep the defaults
	// MinPositive / MaxNegative are the lowest positive and the highest negative pair score (max of the two
	// similarities); Separable is MinPositive > MaxNegative, i.e. some threshold labels every pair right.
	MinPositive  float64          `json:"min_positive_score"`
	MaxNegative  float64          `json:"max_negative_score"`
	Separable    bool             `json:"separable"`
	BeatsDefault bool             `json:"beats_default"` // the best grid pair has a higher F1 than the defaults
	Rows         []CalibrationRow `json:"rows,omitempty"`
}

// LabelingLineage is the deterministic truth labeling: a class belongs to a rule when the rule already rests on the
// class or one of its actions through its non-abstract evidence or violations, or the class or one of its actions is
// linked to the rule (LedgerRef). It needs no model and no person, and it is what the calibration can be honest about.
const LabelingLineage = "lineage"

// Calibrate scores every depth-1 class under the abstract roots of every live rule of ls against the rule's wording,
// labels each pair by lineage, and searches the threshold grid (0.05..0.60 x 0.05..0.80, step 0.05) for the best F1
// (ties: higher precision, then the stricter pair). Nothing is changed: the defaults in code stay generic, and the
// calibration only reports whether the ledger's own truth table supports a different pair.
func Calibrate(ls *ledger.State, st *store.State) CalibrationReport {
	rep := CalibrationReport{Labeling: LabelingLineage}
	if ls == nil || st == nil {
		rep.Insufficient = true
		return rep
	}
	for _, r := range ls.Sorted(func(r *ledger.LedgerRule) bool { return r.MergedInto == "" && r.Status != ledger.StatusRetired }) {
		abs := ledger.AbstractBoundIDs(r, st)
		if len(abs) == 0 {
			continue
		}
		rep.Rules++
		text := strings.TrimSpace(r.Text + " " + r.Exception)
		_, cands := ledger.ScoreClasses(st, text, abs, ledger.DefaultClassThresholds())
		own := map[string]bool{}
		for _, id := range ledger.RuleRootIDs(r) {
			if !slices.Contains(abs, id) {
				own[id] = true
			}
		}
		for _, c := range cands {
			rep.Rows = append(rep.Rows, CalibrationRow{Rule: AnonID(r.ID), Class: AnonID(c.ClassID),
				Jaccard: c.Jaccard, Overlap: c.Overlap, Label: classBelongs(st, r.ID, c.ClassID, own)})
		}
	}
	rep.Pairs = len(rep.Rows)
	rep.MinPositive = math.Inf(1)
	for _, row := range rep.Rows {
		sc := max(row.Jaccard, row.Overlap)
		if row.Label {
			rep.Positives++
			rep.MinPositive = min(rep.MinPositive, sc)
		} else {
			rep.MaxNegative = max(rep.MaxNegative, sc)
		}
	}
	if rep.Positives == 0 {
		rep.MinPositive = 0
	}
	rep.Separable = rep.Positives > 0 && rep.Positives < rep.Pairs && rep.MinPositive > rep.MaxNegative
	rep.Default = scoreAt(rep.Rows, ledger.DefaultClassThresholds())
	rep.Best = rep.Default
	if rep.Positives == 0 || rep.Positives == rep.Pairs {
		rep.Insufficient = true
		return rep
	}
	for j := 0.05; j <= 0.601; j += 0.05 {
		for o := 0.05; o <= 0.801; o += 0.05 {
			th := ledger.ClassThresholds{Jaccard: math.Round(j*100) / 100, Overlap: math.Round(o*100) / 100}
			s := scoreAt(rep.Rows, th)
			rep.GridSize++
			if better(s, rep.Best) {
				rep.Best = s
			}
		}
	}
	rep.BeatsDefault = rep.Best.F1 > rep.Default.F1
	return rep
}

func classBelongs(st *store.State, ruleID, classID string, own map[string]bool) bool {
	c := st.Entries[classID]
	if c == nil {
		return false
	}
	if own[classID] || strings.TrimSpace(c.LedgerRef) == ruleID {
		return true
	}
	for _, mid := range c.Members {
		if own[mid] {
			return true
		}
		if m := st.Entries[mid]; m != nil && strings.TrimSpace(m.LedgerRef) == ruleID {
			return true
		}
	}
	return false
}

func scoreAt(rows []CalibrationRow, th ledger.ClassThresholds) ThresholdScore {
	s := ThresholdScore{Thresholds: th}
	for _, r := range rows {
		pred := th.Pass(r.Jaccard, r.Overlap)
		switch {
		case pred && r.Label:
			s.TP++
		case pred && !r.Label:
			s.FP++
		case !pred && r.Label:
			s.FN++
		default:
			s.TN++
		}
	}
	if s.TP+s.FP > 0 {
		s.Precision = round3(float64(s.TP) / float64(s.TP+s.FP))
	}
	if s.TP+s.FN > 0 {
		s.Recall = round3(float64(s.TP) / float64(s.TP+s.FN))
	}
	if s.Precision+s.Recall > 0 {
		s.F1 = round3(2 * s.Precision * s.Recall / (s.Precision + s.Recall))
	}
	return s
}

func better(a, b ThresholdScore) bool {
	if a.F1 != b.F1 {
		return a.F1 > b.F1
	}
	if a.Precision != b.Precision {
		return a.Precision > b.Precision
	}
	return a.Thresholds.Jaccard+a.Thresholds.Overlap > b.Thresholds.Jaccard+b.Thresholds.Overlap
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }
