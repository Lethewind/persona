package rulebooks

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestAuditRetentionRebuildsCounts(t *testing.T) {
	now := time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC)
	l := auditLedger{}
	for i := range maxSamples + 2 {
		l.Samples = append(l.Samples, sample{Message: fmt.Sprint(i), At: now.Unix(), Verdict: "violation",
			Findings: []finding{{RuleID: "one"}, {RuleID: "two"}}})
	}
	l.Samples[0].At = now.Add(-retention).Unix()
	l.Samples[1].Target.Session = "evicted"
	l.trim(now)
	if len(l.Samples) != maxSamples || l.Samples[0].Message != "2" || len(l.Counts) != 2 || l.Counts[0].Count != maxSamples {
		t.Fatalf("retention left %d samples and %v counts", len(l.Samples), l.Counts)
	}
	l.trim(now.Add(retention))
	raw, err := json.Marshal(l)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("expired data retained: %s", raw)
	}
}

func TestAuditSummaryStableRankingAndBoundaries(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)
	h := AuditHistory{samples: []sample{
		{At: start.Unix() - 1, Verdict: "compliant"},
		{At: start.Unix(), Verdict: "violation", Findings: []finding{{"b", "First."}, {"a", "First."}, {"c", "Only."}}},
		{At: end.Unix() - 1, Verdict: "violation", Findings: []finding{{"a", "Second."}, {"b", "Second."}}},
		{At: end.Unix(), Verdict: "compliant"},
	}}
	s := h.Summary(start, end)
	if s.Sampled != 2 || s.Compliant != 0 || s.Violations != 5 || len(s.TopRepeated) != 2 || s.TopRepeated[0].RuleID != "a" ||
		s.TopRepeated[1].Summary != "Second." || len(s.Examples) != 3 || s.Examples[2].RuleID != "c" {
		t.Fatal(s)
	}
	if h.Summary(end, end) != nil {
		t.Fatal("empty window gained samples")
	}
}
